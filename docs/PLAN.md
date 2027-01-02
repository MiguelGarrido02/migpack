# migpack — Project Plan

_Last updated: January 2027. Current phase: 0 (foundations)._

## 1. What migpack is

migpack is an open-source planner for NVIDIA Multi-Instance GPU (MIG). Users ask for GPU
memory — "18 GB, hardware-isolated" — instead of a profile name. migpack decides which GPU,
which MIG profile and which placement each request gets, and when it is worth rearranging
running partitions so that more requests fit.

MIG cuts a GPU into hardware-isolated instances, but only in fixed sizes (on an H100 80GB:
10, 20, 40 or 80 GB) and only at fixed positions. Two consequences drive this project:

- **Rounding waste.** A request for 15 GB gets a 20 GB instance.
- **Fragmentation.** A GPU can have enough free memory for a request and still be unable to
  create the partition, because the free slices are in the wrong places.

Creating a right-sized partition when a job arrives, and destroying it when the job ends,
already exists (§3). What nobody ships is the layer that decides *where* partitions go with
the next jobs in mind, and that *rearranges* running ones when that pays off. That layer is
migpack.

## 2. Principles

1. **Simulation first, hardware last.** Everything that can be decided in a simulator is
   decided there. Money is spent on hardware once, to measure the handful of numbers a
   simulator cannot know, and only after the simulator has shown what those numbers need to
   be.
2. **Unknowns are parameters.** Where a cost is unknown — how long a MIG instance takes to
   create, how long a checkpoint takes — the simulator sweeps it. The output is a break-even
   curve ("defragmentation pays off while moving 20 GB takes under *X* seconds"), so the
   hardware session checks a number against a threshold instead of exploring.
3. **One planner, three harnesses.** The planning logic is a pure Go library with no I/O. The
   same code runs in the simulator, in a Kubernetes cluster without GPUs, and on real
   hardware, so what is measured is what ships.
4. **Build only the missing layer.** Creating partitions is the NVIDIA DRA driver's job,
   queueing and quotas are Kueue's, multi-cloud launching is SkyPilot's. migpack sits between
   them and reimplements none of them.
5. **Every claim against a baseline.** Each policy is compared, on the same workloads and
   seeds, with first-fit — what the Kubernetes scheduler does today when several partitions
   match a request.

## 3. Prior art and the gap

Summary only; sources and details are in [research/prior-art.md](research/prior-art.md).

| Project | Creates partitions on demand | Places with later jobs in mind | Rearranges running partitions | Status |
|---|---|---|---|---|
| NVIDIA DRA driver (`DynamicMIG`) | Yes | No — the scheduler takes a matching partition | No | Alpha |
| HAMi | Yes, through mig-parted | Not documented | No | Experimental for MIG |
| Red Hat Dynamic Accelerator Slicer | Yes | Not documented | No; MIG-aware preemption is on its roadmap | Tech Preview, OpenShift only |
| nebuly-ai/nos | Yes, repartitions for pending pods | Not documented | Not documented | No commits since April 2024 |
| Run:ai Dynamic MIG | Yes | — | — | Removed since v2.19; reason unpublished |
| SkyPilot | No MIG, DRA or fractional GPU support | — | — | — |

Research prototypes — MIG-serving, MISO, MIGM, Flex-MIG, GRMU and the fragmentation-aware
scheduler of arXiv:2512.16099 — report double-digit gains in makespan or completion time from
better placement and migration, in their own settings. None published code that we found.

## 4. Architecture

```
SkyPilot · CLI · JupyterHub · kubectl   which cluster; what the user asks for       (exists)
                 │
Kueue                                    queue, quotas, priorities                   (exists)
                 │
migpack                                  which GPU, profile and placement;
                                         when to replan; which jobs to move          (this project)
                 │
Kubernetes DRA + NVIDIA DRA driver       creates and destroys MIG instances          (exists)
```

A request's life:

1. A pod asks for memory through annotations (`migpack.io/memory`, `migpack.io/class`,
   `migpack.io/checkpoint`) and a claim for one device of the MIG class.
2. A `MutatingAdmissionPolicy` holds the pod with a scheduling gate.
3. The planner picks GPU, profile and placement (L1), or leaves the pod queued.
4. migpack allocates the claim to that device and lifts the gate; kube-scheduler binds the
   pod ([ADR 0004](adr/0004-pin-by-allocating-the-claim.md)).
5. The DRA driver creates the instance when the pod is prepared on the node, and destroys it
   when the claim is released.
6. A release triggers L2. A request that cannot be placed although the capacity exists
   triggers L3, which evicts preemptible pods and holds the freed placement for it.

## 5. The three levels

Ordered by cost. Each level runs only when the cheaper ones cannot help.

### L1 — Place (on arrival; free)

Choose GPU, profile and placement for one request. Nothing running is touched.

Candidates, each evaluated against first-fit:

- **best-fit** — the smallest profile that fits, on the tightest GPU;
- **minimum fragmentation cost** — FragCost, from arXiv:2512.16099;
- **maximum reachability** — the successor state from which the most complete configurations
  remain reachable, from MIGM (arXiv:2508.18556);

### L2 — Replan (on release; nearly free)

With partitions created per job and destroyed on release, freed slices merge on their own:
there is nothing to repack. What a release does create is a decision. L2 re-solves the queue
as a batch instead of first-come, first-served, and keeps reservations so that large requests
are not starved by a stream of small ones. It touches only free slices.

A warm pool of pre-created idle partitions was considered and dropped: the DRA driver creates
and destroys an instance per claim, so there is nothing to keep warm.

### L3 — Defragment (when blocked; expensive)

Triggered when a request has waited for a while although some GPU would hold it if its
partitions were rearranged. L3 searches for the cheapest set of moves that makes room, moving
the jobs in the way into free placements elsewhere, and applies it if it costs less than a cap
in GB·s of disrupted work. Sending jobs back to the queue instead is optional.

Each job declares a class, and the class sets what a move costs:

| Class | Typical workload | How it moves | Cost of a move |
|---|---|---|---|
| `pinned` | production inference, notebooks | never | — |
| `preemptible` | training that checkpoints itself | stop, requeue, resume from its last checkpoint | work since that checkpoint, plus restart |
| `migratable` | any CUDA process | freeze with `cuda-checkpoint` and CRIU, restore in the new partition | proportional to the GPU memory in use |

Guardrails: a maximum number of moves per job, a cooldown between rearrangements, and jobs sent
back to the queue must be smaller in total than the request, so evictions cannot cascade.

Whether `migratable` works across MIG instances is unknown (§12). If it does not, L3 works
with `preemptible` jobs only.

### Planner interface (sketch)

```go
type Planner interface {
	// L1: where one request goes now, or false to leave it queued.
	Place(state ClusterState, req Request) (Placement, bool)
	// L2: what to start after a release, solving the queue as a batch.
	Replan(state ClusterState, queue []Request) []Placement
	// L3: the cheapest moves that let a blocked request fit, if they pay off.
	Defragment(state ClusterState, blocked Request, costs CostModel) (MovePlan, bool)
}
```

## 6. Language and tooling

**Go** for everything that runs: planner, simulator, controller and hardware probe
([ADR 0001](adr/0001-go-for-all-runtime-code.md)).

- The Kubernetes side — client-go, controller-runtime, the DRA APIs, the NVIDIA DRA driver,
  Kueue — is written in Go; sharing its types beats wrapping it.
- NVIDIA's NVML bindings, go-nvml, are Go and ship mocks, so the hardware probe can be
  written and tested without a GPU.
- A discrete-event simulator in Go sweeps millions of events per parameter point on a laptop.
- It matches [gpu-sim](https://github.com/MiguelGarrido02/gpu-sim), whose MIG model this
  project starts from and whose simulated cluster it is tested on.

Reports are markdown tables printed by `migpack-sim` from its own results, so no second
language is needed.

Tooling: Go 1.27; `gofmt` and `go vet` in CI; `make check` as the one local entry point;
GitHub Actions, which is free for public repositories.

## 7. Repository layout

```
migpack/
├── cmd/
│   ├── migpack-sim/          simulator CLI                              (Phase 1)
│   ├── migpack-controller/   Kubernetes controller                      (Phase 3)
│   ├── migpack/              user CLI: submit -memory 18                (Phase 3)
│   └── migpack-probe/        hardware measurement tool                  (Phase 4)
├── pkg/                      importable by other projects
│   ├── geometry/             MIG profiles, placement tables, slice arithmetic
│   └── planner/              L1 place · L2 replan · L3 defragment; pure, no I/O
├── internal/
│   ├── sim/                  discrete-event engine and cost model
│   ├── trace/                workload generators and trace loaders
│   ├── metrics/              utilisation, fragmentation and wait-time accounting
│   ├── controller/           reconciler, inventory, e2e tests           (Phase 3)
│   ├── probe/                NVML experiments                           (Phase 4)
│   └── replay/               a trace replayed on a cluster: migpack replay (Phase 4)
├── configs/                  example clusters and policy configurations (Phase 1)
├── experiments/              one folder per experiment: config, README, summary (Phase 1)
├── traces/                   download scripts; the data is never committed (Phase 1)
├── deploy/helm/migpack/      Helm chart                                 (Phase 3)
├── docs/
│   ├── PLAN.md               this file
│   ├── adr/                  architecture decision records
│   └── research/             prior art and reading notes
└── .github/workflows/        CI
```

Folders marked with a phase are created when that phase starts.

`pkg/` holds what other projects may import — notably `geometry`, which gpu-sim could consume
instead of its internal copy. Everything else lives in `internal/`.

## 8. Phases

The cost of each phase is cloud spend. Everything before Phase 4 runs on a laptop and in free
CI.

### Phase 0 — Foundations · €0

- Repository, licence, CI, this plan, the first ADRs and the prior-art notes.
- `pkg/geometry`: MIG profiles for A100, H100, H200 and B200, starting from gpu-sim's model.
  Placement tables are exact where NVIDIA publishes them as text (A100, through
  `nvidia-smi mig -lgipp`) and use the aligned approximation elsewhere. Each table records
  its provenance.
- Tests that reproduce NVIDIA's max-instances column for every model.

**Exit:** `make check` green in CI, and the geometry tests pass.

### Phase 1 — Simulator and L1 · €0

- `internal/sim`: discrete-event engine (arrival, partition ready, job end, release) with a
  cost model whose latencies are parameters.
- `internal/trace`: a synthetic generator first, then public traces (§9).
- `internal/metrics` and `cmd/migpack-sim`, which writes one results file per run.
- `pkg/planner`: first-fit as the baseline, then the L1 candidates.
- `experiments/001-l1-placement`: the L1 candidates against first-fit.

**Exit:** deterministic runs (same seed, same result), and a report that compares the L1
candidates on synthetic workloads and on one public trace.

**Gate A.** If no L1 candidate beats first-fit by a meaningful margin — proposed: 5 points of
useful memory utilisation, or a 20% lower p95 wait — re-scope before going further.

**Outcome (January 2027): not met** on homogeneous clusters; rounding waste and large-job
starvation dominate, not fragmentation. Re-scoped: best-fit minimises rounding waste, which
helps mixed clusters, and Phase 2 targets large-job wait. See
[experiments/001-l1-placement](../experiments/001-l1-placement/README.md).

### Phase 2 — L2 and L3 in simulation · €0

- L2: batch replanning on release and reservations against starvation.
- L3: move search, the cost model per job class, and the guardrails.
- Sensitivity sweeps over creation and destruction latency, checkpoint and restore
  bandwidth, and checkpoint interval.
- `experiments/002-l2-replan` and `experiments/003-l3-defragment`.

**Exit:** break-even curves that state which measured values would make L3 worth it.

**Gate B.** If L3 pays off only under costs that nothing plausible reaches, drop migration and
keep preemption.

**Outcome: met.** Compaction cuts the p95 wait of whole-GPU jobs by 40–60% at every cost swept,
including 0.1 GB/s migration and preemption without checkpoints, for a few minutes more median
wait. Preemption with checkpoints matches migration, so Phase 3 acts on preemptible jobs first.
L2 reservations and evicting jobs back to the queue trade much more median for tail wait and
stay off by default; the warm pool is dropped because the DRA driver owns instance lifetime. See
[experiments/002-l2-replan](../experiments/002-l2-replan/README.md) and
[experiments/003-l3-defragment](../experiments/003-l3-defragment/README.md).

### Phase 3 — Kubernetes without GPUs · €0

- `internal/controller` and `cmd/migpack-controller`: scheduling gates, pinning and release
  handling.
- Tested on a kind + KWOK cluster whose GPUs, partitionable `ResourceSlice`s and MIG counters
  are published by gpu-sim.
- A differential test: one arrival sequence, fed through the simulator and through the
  cluster, must produce the same decisions.
- How migpack works alongside Kueue; `cmd/migpack`; the Helm chart.

**Exit:** the end-to-end suite is green in CI on the simulated cluster.

**Outcome: met.** The controller allocates each claim to the exact device the planner chose
([ADR 0004](adr/0004-pin-by-allocating-the-claim.md)), and on a kind cluster with gpu-sim's
H100s a random sequence of arrivals and deletions leaves exactly the placements the planner
computes. L3 runs as the simulator measured it: preemptible pods are evicted and each
replacement gets the destination the plan kept for it. Only migpack allocates MIG claims, so
kube-scheduler cannot double-book a device, and a pod whose allocation kube-scheduler undoes
is placed again on another node. With Kueue, migpack places a pod once Kueue admits it.

Left for later: migratable jobs are not moved (no checkpoint mechanism yet), only the oldest
starving request gets L3, moves of a job evicted back to the queue are not counted, and L3's
kept destinations live in the controller's memory.

### Phase 4 — Hardware validation · first spend, time-boxed

One MIG-capable GPU with root access, rented by the hour. H100 80GB is preferred, because its
placement table is not published. Proposed cap: €50 and one session of four to six hours.
Protocol in §10.

**Exit:** measured values replace the swept parameters, and the Phase 1–2 reports are re-run
with them.

### Phase 5 — v0.1.0 · €0

Release binaries and the chart; documentation; a write-up of the results; and a proposal to
SkyPilot for memory-based GPU requests on clusters that run migpack.

## 9. Simulator

**Inputs**

- A cluster: GPU models and counts.
- A workload: per request, arrival time, duration, memory, isolation level, job class and,
  for preemptible jobs, checkpoint interval.
- A policy configuration and a seed.

**Events:** request arrives · partition ready, after the creation latency · job ends ·
partition released, after the destruction latency · move starts · move ends.

**Cost-model parameters**, swept until Phase 4 measures them: creation latency per profile;
destruction latency; slowdown of neighbouring instances during a reconfiguration; checkpoint
and restore bandwidth; restart overhead; lost work for preemptible jobs, uniform over the
checkpoint interval.

**Workloads**

1. Synthetic: Poisson arrivals, memory requests drawn from configurable mixtures, log-normal
   durations. Used first, because every property is under control.
2. Public traces, downloaded and characterised in Phase 1: Alibaba `cluster-trace-gpu-v2023`
   (fractional GPU requests) and `cluster-trace-gpu-v2020`, Microsoft Philly and SenseTime
   Helios. None of them records MIG memory requests, so the mapping from each trace's
   request to gigabytes is an explicit, documented assumption per trace — and is swept like
   any other unknown.

Traces are downloaded by a script into `traces/` and never committed.

**Outputs:** one JSON file per run, holding the configuration and its hash, the seed, the git
commit and the metrics (§11). Plots are generated from those files, never by hand.

## 10. Hardware validation protocol (Phase 4)

Prepared in advance: `cmd/migpack-probe` is written and dry-run against go-nvml's mocks, and
`migpack replay` on kind, so the paid session only executes. The runbook is
[experiments/hw-001](../experiments/hw-001/README.md).

Before paying, confirm that the provider lets you enable MIG: root on bare metal, or a VM
with the GPU passed through.

| # | Experiment | Answers |
|---|---|---|
| E1 | Dump `nvidia-smi mig -lgip` and `-lgipp` | Exact profiles and placements of the rented model |
| E2 | Create and destroy each profile on an idle GPU, 30 times | Creation and destruction latency |
| E3 | The same while the other instances run a compute and memory load | Whether reconfiguration disturbs neighbours, and by how much |
| E4 | `cuda-checkpoint` and CRIU: freeze on one instance, restore on another — same profile at another placement, then a larger profile — at several memory sizes | Whether `migratable` works across MIG instances, and its cost per GB |
| E5 | k3s, the NVIDIA DRA driver with `DynamicMIG`, and migpack, replaying a short trace | End-to-end behaviour on real hardware |

Raw outputs go to `experiments/hw-001/`. A teardown checklist ends the session so that nothing
keeps billing.

## 11. Metrics

- **Useful memory utilisation** — requested GB × time, over total GB × time. The headline
  number.
- **Allocated memory utilisation** — the same with allocated GB. The gap to useful
  utilisation is rounding waste.
- **Fragmentation** — per profile, the partitions lost to placement (ideal minus actual, as
  gpu-sim defines it), plus FragCost for comparison with the literature.
- **Wait time** — p50, p95 and p99 per request size, so that starvation of large requests
  shows.
- **Job completion time** and **makespan**.
- **Move overhead** — number of moves, GPU-seconds lost to them, and the most moves any single
  job suffered.

## 12. Risks and open questions

- **Pinning the placement.** Settled in Phase 3 by writing the claim's allocation
  ([ADR 0004](adr/0004-pin-by-allocating-the-claim.md)). It relies on kube-scheduler keeping
  an allocation it did not make, which is how DRA's own claim reuse works but is not a
  documented contract for third parties.
- **`DynamicMIG` is alpha.** Its API and behaviour may change. [ADR 0003](adr/0003-actuate-through-the-dra-driver.md)
  keeps a fallback: a node agent that drives NVML directly, as nos did.
- **Placement tables.** NVIDIA publishes placements as text only for A100. For H100, H200
  and B200 the simulator uses an approximation until E1.
- **Reconfiguration latency and interference.** There is no published figure for creating one
  instance while others run. Flex-MIG reports 100–120 s for a full reconfiguration through
  mig-manager, which is a different operation.
- **Migration across MIG instances.** From driver 580, `cuda-checkpoint` moves processes
  between whole GPUs. On MIG it cannot checkpoint yet: NVIDIA says support is coming
  ([NVIDIA/cuda-checkpoint#42](https://github.com/NVIDIA/cuda-checkpoint/issues/42)). Until
  it ships, `migratable` jobs are moved as `preemptible` ones; E4 checks the current driver.
- **Workload realism.** No public trace records MIG memory requests. Conclusions hold only as
  far as the mapping assumptions do, which is why each is documented and swept.
- **The ecosystem moves.** NVIDIA could ship smarter placement in its own driver. Keeping
  `pkg/planner` a standalone library keeps the work useful either way.

## 13. Definition of done for v0.1.0

- Simulator, L1–L3 and controller released, with every report reproducible from the
  repository.
- The end-to-end suite green on the simulated cluster.
- Phase 4's measured values in the reports.
- A quick start for each of the three harnesses: the simulator, kind, and a real GPU.

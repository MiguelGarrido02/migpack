# Prior art

_Collected January 2027. Statements are as the cited pages made them at that date; maturity
and versions move quickly, so check the source before relying on one._

## What MIG allows

- Once a GPU is in MIG mode, GPU and compute instances are created and destroyed dynamically.
  Enabling MIG mode needs a GPU reset on A100/A30; from Hopper on it does not, but the mode no
  longer persists across reboots.
  ([Deployment considerations](https://docs.nvidia.com/datacenter/tesla/mig-user-guide/deployment-considerations.html),
  [Getting started](https://docs.nvidia.com/datacenter/tesla/mig-user-guide/getting-started-with-mig.html))
- Profiles are fixed per model: on an H100 80GB, `1g.10gb` (up to 7), `1g.20gb` (4),
  `2g.20gb` (3), `3g.40gb` (2), `4g.40gb` (1) and `7g.80gb` (1); on a B200 180GB, `1g.23gb`,
  `1g.45gb`, `2g.45gb`, `3g.90gb`, `4g.90gb` and `7g.180gb`.
  ([Supported MIG profiles](https://docs.nvidia.com/datacenter/tesla/mig-user-guide/supported-mig-profiles.html))
- Placements are published as text only for A100, through `nvidia-smi mig -lgipp`: `1g.5gb`
  starts at 0–6, `2g.10gb` at 0, 2 or 4, `3g.20gb` at 0 or 4, `4g.20gb` and `7g.40gb` at 0.
- No resize operation is documented: changing an instance means destroying its compute
  instances, then the GPU instance, then creating a new one.

## Dynamic MIG today

- **NVIDIA DRA driver, `DynamicMIG`.** Alpha and off by default. It advertises every valid
  profile and placement as a device that consumes shared per-GPU counters, lets the scheduler
  choose one, creates the instance when the pod is prepared and destroys it when the claim is
  released. Requests can select by profile or by memory capacity in CEL. It needs Kubernetes
  1.34+ with `DRAPartitionableDevices` (on by default from 1.36), is mutually exclusive with
  the driver's MPS support, and destroys any partitions it did not create when its plugin
  starts. Nothing in its documentation covers fragmentation, rearrangement or preemption.
  ([MIG guide](https://dra-driver-nvidia-gpu.sigs.k8s.io/docs/guides/gpu-allocation/mig/),
  [GPU allocation concepts](https://dra-driver-nvidia-gpu.sigs.k8s.io/docs/concepts/gpu-allocation/),
  [ResourceSlice attributes](https://dra-driver-nvidia-gpu.sigs.k8s.io/docs/reference/resourceslice-attributes/),
  [KEP-4815](https://www.kubernetes.dev/resources/keps/4815/))
- **HAMi.** Dynamic MIG through mig-parted, with MIG nodes and its software slicing (HAMi-core)
  in one pool under the same resource names; labelled experimental in vendor packaging. HAMi
  is moving its resource model onto DRA.
  ([Dynamic MIG](https://docs.alauda.io/hami/2.9/usage/dynamic-mig.html),
  [Does Kubernetes DRA replace HAMi?](https://www.cncf.io/blog/2026/08/07/does-kubernetes-dra-replace-hami/))
- **Red Hat Dynamic Accelerator Slicer** (formerly InstaSlice). Holds pods with scheduling
  gates until a slice is available; slices live as long as the pod. Technology Preview on
  OpenShift 4.20; MIG-aware preemption is listed as a possible later phase.
  ([OpenShift docs](https://docs.redhat.com/en/documentation/openshift_container_platform/4.20/html/hardware_accelerators/das-about-dynamic-accelerator-slicer-operator),
  [Red Hat Developer](https://developers.redhat.com/articles/2025/10/14/dynamic-gpu-slicing-red-hat-openshift-and-nvidia-mig))
- **nebuly-ai/nos.** Watched pending pods and searched for the MIG or MPS partitioning that
  would schedule the most of them — "a cluster autoscaler for GPU partitions". Apache-2.0; no
  commits since April 2024.
  ([Repository](https://github.com/nebuly-ai/nos),
  [Overview](https://nebuly-ai.github.io/nos/dynamic-gpu-partitioning/overview))
- **Run:ai Dynamic MIG.** Configured MIG profiles from user requests; deprecated from v2.19 and
  no longer supported. No reason is published.
  ([MIG profiles](https://run-ai-docs.nvidia.com/saas/platform-management/aiinitiatives/resources/mig-profiles))

## Adjacent

- **KAI Scheduler + gpu-fractioning (CUDA 13.4).** Not MIG: an enforced per-container memory
  limit and a compute mode (time-slicing or SM sharing) on top of MPS. Exact sizes, weaker
  isolation. ([NVIDIA blog](https://developer.nvidia.com/blog/memory-enforced-gpu-sharing-in-kubernetes-with-nvidia-cuda-13-4/),
  [KAI Scheduler](https://github.com/NVIDIA/KAI-Scheduler))
- **cuda-checkpoint.** Suspends a process's CUDA state so that CRIU can checkpoint it. From
  driver 580 it can restore onto a different GPU through a UUID map. It does not support UVM
  memory, and nothing documents restoring into a different MIG instance.
  ([Repository](https://github.com/NVIDIA/cuda-checkpoint),
  [Checkpointing CUDA applications with CRIU](https://developer.nvidia.com/blog/checkpointing-cuda-applications-with-criu))
- **SkyPilot.** Its Kubernetes support counts whole `nvidia.com/gpu` devices. A pull request
  showing MIG availability was closed unmerged, and the issue asking for DRA discovery was
  closed as stale.
  ([Kubernetes setup](https://docs.skypilot.ai/en/latest/reference/kubernetes/kubernetes-setup.html),
  [issues mentioning MIG](https://github.com/skypilot-org/skypilot/issues?q=MIG))

## Research

| Paper | Idea | Reconfiguration | Moves jobs | Reported result |
|---|---|---|---|---|
| [MIG-serving](https://arxiv.org/abs/2109.11067) | Serving as a reconfigurable machine scheduling problem | — | — | Kubernetes implementation on 24 A100s |
| [MISO](https://arxiv.org/abs/2207.11428) | Predict the best partition from a short MPS run | Repartitions | — | 49% lower average JCT than unpartitioned |
| [GRMU](https://arxiv.org/abs/2502.01909) | VM placement on MIG in cloud data centres, quota baskets | Per VM | Intra- and inter-GPU | +22% acceptance, −17% active hardware |
| [MIGM](https://arxiv.org/abs/2508.18556) | Choose the state with the most reachable configurations; predict memory, restart on OOM | In the background | Restart, no checkpoint | Up to 6.2× throughput on general workloads |
| [Flex-MIG](https://arxiv.org/abs/2511.09143) | Fix small instances once, aggregate them logically through NCCL | Avoided by design | No | Up to 17% makespan; measures 100–120 s per reconfiguration through mig-manager |
| [arXiv:2512.16099](https://arxiv.org/abs/2512.16099) | FragCost metric, conditional load balancing | Destroys idle instances only | Replica started before the original stops | 13–35% makespan |

None of them links to code.

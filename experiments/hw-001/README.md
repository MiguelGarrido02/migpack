# hw-001: one rented H100

The paid session of Phase 4 ([PLAN §10](../../docs/PLAN.md#10-hardware-validation-protocol-phase-4)).
Everything here was dry-run before paying: `migpack-probe` against NVIDIA's NVML mocks,
`migpack replay` on kind, `e4.sh` with stubbed tools. The session only executes. Cap: €50,
at most six hours. Outputs go to `out/` and are committed as they are.

Work inside `tmux` from `migpack/experiments/hw-001/` on the host: an SSH drop kills what runs
in the foreground, and the probe or the replay would leave instances or pods behind.

## Provider

Container clouds (RunPod, Vast.ai) cannot enable MIG. Of the VM clouds, prices seen 2027-01-02:

| Provider | 1× H100 | MIG by the user |
|---|---|---|
| DigitalOcean GPU Droplet | $4.41/h, per second | Its tutorial runs `nvidia-smi -i 0 -mig 1` on a single H100 |
| Scaleway H100-1-80G | €2.73/h, per minute | Documented, but the quota needs a support ticket days ahead |
| Lambda | $3.79/h PCIe, per minute | Documented on GH200 only; often out of stock |

Hopper enables MIG without a GPU reset, so a passthrough VM is enough; MIG mode does not
survive a reboot. Powered-off instances may still bill: delete, never stop.

## Before paying

- The image is Ubuntu 22.04 or later, since `migpack-probe` needs glibc 2.34, with driver 580
  or later and `nvidia-container-toolkit`; PyTorch for `load.py` and `hold.py`, importable by
  root too since `e4.sh` runs under sudo (otherwise `sudo apt-get install -y python3-pip &&
  sudo pip install torch`, with `--break-system-packages` on 24.04; a few GB, so start it
  first); and `cuda-checkpoint` on root's PATH, from NVIDIA's repository if missing:
  `sudo curl -fLo /usr/local/bin/cuda-checkpoint https://raw.githubusercontent.com/NVIDIA/cuda-checkpoint/main/bin/x86_64_Linux/cuda-checkpoint && sudo chmod +x /usr/local/bin/cuda-checkpoint`.
- Build: `make probe-linux`, and the controller image for E5:
  `docker buildx build --platform linux/amd64 -t migpack-controller:hw -o type=docker,dest=experiments/hw-001/migpack-controller.tar .`
- Generate E5's trace: `go run ./cmd/migpack-sim trace synthetic -o experiments/hw-001/e5.csv experiments/hw-001/replay.yaml`.
- Copy, keeping the layout: `rsync -a --relative bin/linux-amd64 deploy/helm experiments/hw-001 HOST:migpack/`.
- Set a spending alert or a prepaid limit, and note the hourly price and the start time.

## First five minutes, or stop

```sh
cd ~/migpack/experiments/hw-001 && mkdir -p out
nvidia-smi --query-gpu=name,driver_version,mig.mode.current --format=csv
nvidia-smi -q | grep -i -A1 virtualization      # Pass-Through or None; vGPU means stop
sudo systemctl stop dcgm-exporter nvidia-dcgm 2>/dev/null; nvidia-smi --query-compute-apps=pid --format=csv
sudo nvidia-smi -i 0 -mig 1
sudo nvidia-smi mig -i 0 -lgipp
```

If MIG cannot be enabled, or `-lgipp` lists nothing, delete the instance: that is the only
expensive failure, and these commands find it within minutes.

## Order and time

| Step | What | Budget |
|---|---|---|
| E1 | `sudo ../../bin/linux-amd64/migpack-probe placements > out/e1-placements.jsonl`; `nvidia-smi mig -lgip` and `-lgipp` into `out/` | 5 min |
| E4 | `sudo ./e4.sh > out/e4.jsonl`, first because its first move answers a yes-or-no question | 5–45 min |
| E2 | `sudo ../../bin/linux-amd64/migpack-probe reconfig -n 30 > out/e2-steps.jsonl 2> out/e2-summary.jsonl` | 20 min |
| E3 | Reconfiguration under load, below | 30 min |
| E5 | `sudo ./e5-setup.sh`, then the replay, below | 90 min |
| Teardown | Below | 10 min |

**E1** says whether `pkg/geometry`'s H100 table holds: `diffs` should be empty. Two public H100
`-lgipp` outputs already agree with it; NVIDIA's go-nvml mock does not (NVIDIA/go-nvml#229).

**E4** moves a process between MIG instances with `cuda-checkpoint --device-map`, at 1–30 GB.
NVIDIA says checkpointing on MIG is not supported yet (NVIDIA/cuda-checkpoint#42); if the
first move fails, record it and go on: `migratable` then falls back to `preemptible`.

**E3**

```sh
sudo nvidia-smi mig -i 0 -cgi 9:4 -C                  # 3g.40gb at start 4
CUDA_VISIBLE_DEVICES=$(nvidia-smi -L | grep -o 'MIG-[0-9a-f-]*' | head -1) \
  python3 load.py 900 > out/e3-load.jsonl &
sudo ../../bin/linux-amd64/migpack-probe reconfig -n 30 -targets 3g.40gb@0,2g.20gb@0,1g.10gb@2 \
  > out/e3-steps.jsonl 2> out/e3-summary.jsonl
```

Dips in `e3-load.jsonl` at the `at` times of `e3-steps.jsonl` are the interference. The probe
destroys only what it created; once `load.py` ends, `sudo nvidia-smi mig -i 0 -dci` and `-dgi`.

**E5**. The DRA driver enables MIG itself and destroys instances it did not create, so it
comes last. After `e5-setup.sh`:

```sh
../../bin/linux-amd64/migpack replay -kubeconfig /etc/rancher/k3s/k3s.yaml -context default \
  -trace e5.csv -speedup 10 > out/e5-replay.jsonl 2> out/e5-summary.json
```

About 45 minutes: the simulator's makespan is 25,600 trace seconds. The replay stops if a pod
fails by itself; a pod stuck in ContainerCreating shows the DRA driver's error in
`kubectl describe pod`. Then, on the laptop, set `costs.create` and `costs.destroy` in
`replay.yaml` to E2's medians in trace seconds (`createGI` + `createCI`, and `destroyCI` +
`destroyGI`, in ms, times 10/1000) and compare `out/e5-summary.json` with
`migpack-sim run replay.yaml`: same wait, JCT and makespan fields, in trace seconds. The
cluster's wait also holds the instance's creation, which the simulator counts in JCT only.

### Dry run on kind

`replay.yaml`'s workload on 16 simulated H100s at load 1.3 (so it queues), replayed at
`-speedup 30` with the controller's thresholds over 30, against `migpack-sim run` on the same
trace. Trace seconds:

| | wait p50 | p95 | p99 | max | JCT p50 | JCT p99 | makespan |
|---|---|---|---|---|---|---|---|
| migpack-sim | 0 | 371 | 1017 | 1134 | 670 | 5058 | 7931 |
| Cluster | 11 | 461 | 884 | 1032 | 716 | 5278 | 7943 |

The controller behaves as its simulator does. Runs differ by tens of seconds at p95, since a
small delay changes later placements. The replay's poll delays arrivals, starts and completions
by up to its length: polling every second instead of 200 ms, three runs waited about 720 at
p95. Before the controller and the CLI raised client-go's default of 5 requests a second, the
same replay waited ten times longer.

## Teardown

- Copy `out/` back: `rsync -a HOST:migpack/experiments/hw-001/out experiments/hw-001/`.
- Delete the instance and any volume, IP or snapshot it left.
- Check that the provider's billing page shows nothing running, and write the total spent here.

# Upstream findings

Problems found in other projects while building migpack, verified against their latest
`master`/`main`.

## alibaba/clusterdata: `cluster-trace-gpu-v2023/README.md`

Checked at `3858992c`; the README and the CSVs have not changed since 2023. Reported in
[alibaba/clusterdata#272](https://github.com/alibaba/clusterdata/issues/272), fixed by
[alibaba/clusterdata#273](https://github.com/alibaba/clusterdata/pull/273).

1. Line 53 documents `pod_phrase`. The CSV headers, and the README's own sample table (line
   41), say `pod_phase`.
2. The pod sample (lines 43–45) shows `openb-pod-0035` with gpu_spec `V100M16|V100M32`.
   `openb_pod_list_default.csv` has it empty. Only `openb_pod_list_gpuspec25.csv` has that
   value, and there pods 0017 and 0022 are `G3` and `P100`, not empty, so no file reproduces
   the sample.
3. Lines 22, 43–44 and 51 use `nan` for "no constraint". The CSVs hold an empty field; `nan`
   is how pandas prints it.

## Already reported elsewhere

Verified, and already open upstream, so nothing to file:

- [NVIDIA/go-nvml#229](https://github.com/NVIDIA/go-nvml/issues/229): the H100, H200 and B200
  mocks give three placements the compute-slice count as their size (1g.20gb, 3g, 7g), where
  NVML counts memory slices. Two H100s' `nvidia-smi mig -lgipp` outputs, NVIDIA's MIG guide
  and NVIDIA's own k8s-test-infra mock agree on the memory-slice sizes. `internal/probe`'s
  tests override the three.
- [NVIDIA/cuda-checkpoint#42](https://github.com/NVIDIA/cuda-checkpoint/issues/42):
  checkpointing a process on a MIG instance fails; NVIDIA says support is coming.

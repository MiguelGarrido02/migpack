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

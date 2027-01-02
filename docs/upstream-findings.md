# Upstream findings

Problems found in other projects while building migpack, verified against their latest
`master`/`main`. Nothing here has been reported yet.

## alibaba/clusterdata: `cluster-trace-gpu-v2023/README.md`

Checked at `3858992c`; the README and the CSVs have not changed since 2023. Not reported;
the open issue #218 is about something else (running pods with a `deletion_time`).

1. Line 53 documents `pod_phrase`. The CSV headers, and the README's own sample table (line
   41), say `pod_phase`.
2. The pod sample (lines 43–45) shows `openb-pod-0035` with gpu_spec `V100M16|V100M32`.
   `openb_pod_list_default.csv` has it empty. Only `openb_pod_list_gpuspec25.csv` has that
   value, and there pods 0017 and 0022 are `G3` and `P100`, not empty, so no file reproduces
   the sample.
3. Lines 22, 43–44 and 51 use `nan` for "no constraint". The CSVs hold an empty field; `nan`
   is how pandas prints it.

Draft issue:

> **[cluster-trace-gpu-v2023] README: `pod_phrase` typo, sample row not in any CSV, `nan` vs empty `gpu_spec`**
>
> 1. Line 53 documents `pod_phrase`, but the CSV headers (and the sample table header on line 41) use `pod_phase`.
> 2. The pod sample (lines 43–45) shows `openb-pod-0035` with gpu_spec `V100M16|V100M32`, but in `openb_pod_list_default.csv` its gpu_spec is empty. Only `openb_pod_list_gpuspec25.csv` has that value, and there `openb-pod-0017` / `openb-pod-0022` are `G3` / `P100` rather than empty, so no CSV reproduces the sample.
> 3. Lines 22, 43–44 and 51 use `nan` for "no constraint", but the CSVs store an empty field; `nan` is how pandas displays it (`pod_csv_to_yaml.py` already does `fillna('')`).
>
> Suggested fix: `pod_phase` on line 53, regenerate the sample from one file (or name it), and say that an empty `gpu_spec` / `model` means no GPU type constraint. The same README is in hkust-adsl/kubernetes-scheduler-simulator `data/`.

# 001 — L1 placement against first-fit

```bash
migpack-sim run experiments/001-l1-placement/experiment.yaml   # 8 H100, synthetic, 5 seeds
migpack-sim run experiments/001-l1-placement/mixed.yaml        # 4 H100 + 2 H200 + 2 B200
migpack-sim run experiments/001-l1-placement/alibaba.yaml      # 8 H100, Alibaba 2023 trace
```

**Gate A: not met.** No policy beats first-fit by 5 points of useful utilisation or 20% of p95
wait on a homogeneous cluster. Placement cuts fragmentation by up to 5× without changing
utilisation: the queue always holds small jobs that backfill the holes. Two effects dominate
instead:

- **Rounding.** Allocated memory runs 17–25 points above requested memory.
- **Large jobs starve.** Whole-GPU requests wait 15× longer than 1g requests at load 0.8.

On a mixed cluster best-fit, which minimises rounding waste across models, cuts p95 wait by a
third at load 0.6 and less above it; fragmentation-driven policies do worse there because they
ignore waste. Phase 2 therefore targets large-job wait (L2 reservations, L3 moves).

## Synthetic, 8 H100

| placement | workload.synthetic.load | runs | useful util | alloc util | frag | wait p50 | wait p95 | wait p99 | jct p50 | rejected |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| firstfit | 0.6 | 5 | 58.9% | 71.8% | 0.077 | 0s | 12m | 57m | 32m | 0 |
| firstfit | 0.8 | 5 | 76.3% | 93.2% | 0.030 | 12m | 4.7h | 13.3h | 59m | 0 |
| firstfit | 1 | 5 | 79.2% | 96.9% | 0.016 | 40m | 36.1h | 71.6h | 94m | 0 |
| bestfit | 0.6 | 5 | 58.9% | 71.8% | 0.044 | 0s | 13m | 73m | 32m | 0 |
| bestfit | 0.8 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 60m | 0 |
| bestfit | 1 | 5 | 79.3% | 96.9% | 0.008 | 87m | 34.0h | 64.6h | 2.4h | 0 |
| minfrag | 0.6 | 5 | 58.9% | 71.8% | 0.018 | 0s | 14m | 73m | 32m | 0 |
| minfrag | 0.8 | 5 | 76.2% | 93.0% | 0.008 | 10m | 5.0h | 14.2h | 58m | 0 |
| minfrag | 1 | 5 | 79.5% | 97.3% | 0.003 | 72m | 32.3h | 61.9h | 2.1h | 0 |
| maxreach | 0.6 | 5 | 58.9% | 71.8% | 0.023 | 0s | 20m | 89m | 33m | 0 |
| maxreach | 0.8 | 5 | 76.1% | 92.8% | 0.014 | 10m | 5.9h | 13.9h | 58m | 0 |
| maxreach | 1 | 5 | 79.6% | 97.3% | 0.005 | 89m | 33.4h | 63.1h | 2.5h | 0 |

## Synthetic, mixed cluster

| placement | workload.synthetic.load | runs | useful util | alloc util | frag | wait p50 | wait p95 | wait p99 | jct p50 | rejected |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| firstfit | 0.6 | 5 | 58.7% | 76.7% | 0.091 | 0s | 13m | 48m | 32m | 0 |
| firstfit | 0.8 | 5 | 74.6% | 95.6% | 0.029 | 15m | 4.1h | 10.8h | 61m | 0 |
| firstfit | 1 | 5 | 76.3% | 98.1% | 0.012 | 59m | 27.6h | 53.3h | 104m | 0 |
| bestfit | 0.6 | 5 | 58.7% | 73.5% | 0.068 | 0s | 9m | 44m | 32m | 0 |
| bestfit | 0.8 | 5 | 74.9% | 95.5% | 0.015 | 20m | 4.5h | 10.9h | 65m | 0 |
| bestfit | 1 | 5 | 76.1% | 98.5% | 0.003 | 80m | 26.4h | 50.6h | 2.0h | 0 |
| minfrag | 0.6 | 5 | 58.6% | 81.9% | 0.020 | 0s | 23m | 89m | 33m | 0 |
| minfrag | 0.8 | 5 | 74.2% | 97.1% | 0.004 | 36m | 5.9h | 12.2h | 86m | 0 |
| minfrag | 1 | 5 | 74.8% | 98.5% | 0.001 | 68m | 30.6h | 56.2h | 119m | 0 |
| maxreach | 0.6 | 5 | 58.6% | 81.2% | 0.034 | 0s | 27m | 97m | 34m | 0 |
| maxreach | 0.8 | 5 | 72.7% | 96.2% | 0.010 | 36m | 8.7h | 20.7h | 86m | 0 |
| maxreach | 1 | 5 | 74.4% | 98.8% | 0.002 | 102m | 31.2h | 56.6h | 2.5h | 0 |

## Alibaba 2023, 8 H100

| placement | workload.timeScale | runs | useful util | alloc util | frag | wait p50 | wait p95 | wait p99 | jct p50 | rejected |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| firstfit | 0.327 | 1 | 66.4% | 90.1% | 0.022 | 4.6h | 14.3h | 15.5h | 5.5h | 0 |
| firstfit | 0.254 | 1 | 70.2% | 95.8% | 0.010 | 20.2h | 56.0h | 56.5h | 21.4h | 0 |
| firstfit | 0.208 | 1 | 71.0% | 96.7% | 0.012 | 40.2h | 90.3h | 91.0h | 41.2h | 0 |
| bestfit | 0.327 | 1 | 66.6% | 90.4% | 0.003 | 4.0h | 13.9h | 15.2h | 4.9h | 0 |
| bestfit | 0.254 | 1 | 70.2% | 96.0% | 0.001 | 19.8h | 55.4h | 56.0h | 20.4h | 0 |
| bestfit | 0.208 | 1 | 70.7% | 96.9% | 0.001 | 34.5h | 89.8h | 90.4h | 35.4h | 0 |
| minfrag | 0.327 | 1 | 66.5% | 90.3% | 0.001 | 4.3h | 14.1h | 15.4h | 5.2h | 0 |
| minfrag | 0.254 | 1 | 70.0% | 95.8% | 0.001 | 17.7h | 55.8h | 56.4h | 19.1h | 0 |
| minfrag | 0.208 | 1 | 70.9% | 97.0% | 0.002 | 38.8h | 89.5h | 90.2h | 39.4h | 0 |
| maxreach | 0.327 | 1 | 66.3% | 90.0% | 0.003 | 4.6h | 14.5h | 15.4h | 5.4h | 0 |
| maxreach | 0.254 | 1 | 70.4% | 96.2% | 0.001 | 19.8h | 55.4h | 55.9h | 20.7h | 0 |
| maxreach | 0.208 | 1 | 71.0% | 97.2% | 0.001 | 34.1h | 89.1h | 89.8h | 35.9h | 0 |

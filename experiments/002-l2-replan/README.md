# 002 — L2 replanning and reservations

```bash
migpack-sim run experiments/002-l2-replan/experiment.yaml   # 8 H100, synthetic, load 0.8
```

Replanning already happens on every release (`Replan` runs after each batch of events). A
reservation for a request that has waited `reserveAfter` seconds cuts the p95 wait of whole-GPU
jobs from 16 h to 10 h, but holding a GPU empty while it drains costs a point of utilisation
and multiplies the median JCT by 2.5. Largest-first with reservations starves small jobs. L2 on
its own is a poor trade; [003](../003-l3-defragment/README.md) does better without holding
capacity idle.

The warm pool is dropped: the DRA driver creates and destroys an instance per claim
([ADR 0003](../../docs/adr/0003-actuate-through-the-dra-driver.md)), so there is nothing to keep
warm. Creation latency is swept in 003 instead.

| order | placement | reserveAfter | workload.synthetic.load | runs | useful util | alloc util | frag | wait p50 | wait p95 | wait p99 | 8/8 wait p95 | jct p50 | rejected |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| fifo | firstfit | 0 | 0.8 | 5 | 76.3% | 93.2% | 0.030 | 12m | 4.7h | 13.3h | 15.5h | 59m | 0 |
| fifo | firstfit | 1800 | 0.8 | 5 | 74.9% | 91.4% | 0.032 | 111m | 6.6h | 10.7h | 12.8h | 2.7h | 0 |
| fifo | firstfit | 7200 | 0.8 | 5 | 75.0% | 91.6% | 0.032 | 2.4h | 6.7h | 8.6h | 9.5h | 3.2h | 0 |
| fifo | bestfit | 0 | 0.8 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 |
| fifo | bestfit | 1800 | 0.8 | 5 | 75.1% | 91.6% | 0.014 | 99m | 7.0h | 8.9h | 10.5h | 2.5h | 0 |
| fifo | bestfit | 7200 | 0.8 | 5 | 75.2% | 91.7% | 0.015 | 102m | 7.0h | 9.0h | 9.8h | 2.6h | 0 |
| largest | firstfit | 0 | 0.8 | 5 | 76.7% | 93.5% | 0.029 | 6m | 7.5h | 13.3h | 14.3h | 56m | 0 |
| largest | firstfit | 1800 | 0.8 | 5 | 76.3% | 92.3% | 0.029 | 36m | 26.1h | 34.8h | 5.3h | 102m | 0 |
| largest | firstfit | 7200 | 0.8 | 5 | 76.3% | 92.6% | 0.029 | 27m | 16.3h | 24.2h | 7.5h | 87m | 0 |
| largest | bestfit | 0 | 0.8 | 5 | 76.8% | 93.4% | 0.017 | 5m | 6.8h | 15.6h | 19.8h | 53m | 0 |
| largest | bestfit | 1800 | 0.8 | 5 | 76.2% | 92.2% | 0.013 | 35m | 24.1h | 37.5h | 6.1h | 97m | 0 |
| largest | bestfit | 7200 | 0.8 | 5 | 76.0% | 92.3% | 0.015 | 35m | 21.2h | 30.3h | 7.5h | 95m | 0 |

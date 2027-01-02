# 002 — L2 replanning and reservations

```bash
migpack-sim run experiments/002-l2-replan/experiment.yaml   # 8 H100, synthetic, load 0.8
```

Replanning already happens on every release (`Replan` runs after each batch of events). A
reservation for a request that has waited `reserveAfter` seconds cuts the p95 wait of whole-GPU
jobs from 16 h to 9–12 h, but holding a GPU empty while it drains costs 1.5–2 points of
utilisation and multiplies the median JCT by 3.5. Largest-first with reservations starves small jobs. L2 on
its own is a poor trade; [003](../003-l3-defragment/README.md) does better without holding
capacity idle.

The warm pool is dropped: the DRA driver creates and destroys an instance per claim
([ADR 0003](../../docs/adr/0003-actuate-through-the-dra-driver.md)), so there is nothing to keep
warm. Creation latency is swept in 003 instead.

| order | placement | reserveAfter | workload.synthetic.load | runs | useful util | alloc util | frag | wait p50 | wait p95 | wait p99 | 8/8 wait p95 | jct p50 | rejected |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| fifo | firstfit | 0 | 0.8 | 5 | 76.3% | 93.2% | 0.030 | 12m | 4.7h | 13.3h | 15.5h | 59m | 0 |
| fifo | firstfit | 1800 | 0.8 | 5 | 74.8% | 91.2% | 0.030 | 2.7h | 7.2h | 8.4h | 9.2h | 3.6h | 0 |
| fifo | firstfit | 7200 | 0.8 | 5 | 74.8% | 91.3% | 0.032 | 2.6h | 7.0h | 8.8h | 10.0h | 3.4h | 0 |
| fifo | bestfit | 0 | 0.8 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 |
| fifo | bestfit | 1800 | 0.8 | 5 | 74.4% | 90.9% | 0.016 | 2.5h | 7.4h | 9.7h | 11.6h | 3.4h | 0 |
| fifo | bestfit | 7200 | 0.8 | 5 | 74.5% | 90.9% | 0.017 | 2.4h | 7.6h | 9.5h | 11.3h | 3.3h | 0 |
| largest | firstfit | 0 | 0.8 | 5 | 76.7% | 93.5% | 0.029 | 6m | 7.5h | 13.3h | 14.3h | 56m | 0 |
| largest | firstfit | 1800 | 0.8 | 5 | 75.5% | 91.3% | 0.029 | 55m | 30.4h | 44.4h | 5.5h | 119m | 0 |
| largest | firstfit | 7200 | 0.8 | 5 | 75.9% | 91.9% | 0.030 | 50m | 23.8h | 38.1h | 5.8h | 114m | 0 |
| largest | bestfit | 0 | 0.8 | 5 | 76.8% | 93.4% | 0.017 | 5m | 6.8h | 15.6h | 19.8h | 53m | 0 |
| largest | bestfit | 1800 | 0.8 | 5 | 75.9% | 91.6% | 0.015 | 52m | 34.0h | 48.6h | 4.8h | 118m | 0 |
| largest | bestfit | 7200 | 0.8 | 5 | 75.9% | 91.7% | 0.016 | 62m | 27.4h | 40.2h | 6.3h | 2.1h | 0 |

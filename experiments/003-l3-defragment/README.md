# 003 — L3 defragmentation

```bash
migpack-sim run experiments/003-l3-defragment/experiment.yaml   # class mix, L2 and L3 combined
migpack-sim run experiments/003-l3-defragment/migration.yaml    # every job migratable
migpack-sim run experiments/003-l3-defragment/preemption.yaml   # every job preemptible
```

All on 8 H100 at load 0.8 with best-fit, experiment 001's job mix and five seeds; the workload
holds about 77,000 GB·h of work. L3 runs for the oldest request that has waited `defrag.after`
seconds, at most once a minute, and moves each job at most twice. Rows with L3 off and
`defrag.evict: true` duplicate the baseline and are left out.

**Gate B: met.** Compaction, which moves the jobs in the way into free placements elsewhere,
halves the p95 wait of whole-GPU jobs (16 h to 7–10 h) and the overall p99 (14 h to 6–8 h) at
every cost swept, and adds a point of useful utilisation. It moves under 5% of jobs, mostly
small ones, so it barely depends on how fast a job moves:

- **Migration** (checkpoint and restore): 0.1 GB/s does almost as well as 32 GB/s (8.2 h
  against 7.2 h). Slow instance creation (60 s instead of 5 s) hurts the baseline more than it
  hurts L3.
- **Preemption** (restart from the last checkpoint): with a 10-minute checkpoint it matches
  migration and loses 0.16% of the work; without checkpoints it loses 1.6% and still pays off.

Migration is worth keeping but not needed for the gain, so Phase 3 starts with preemption.

**Eviction** (`defrag.evict`) also sends jobs with nowhere to go back to the queue, as long as
they are smaller in total than the request. It cuts the whole-GPU p95 to about 5 h, but moves
20–40% of jobs and raises the median JCT from 1 h to 1.6–2.5 h. With long or no checkpoints, or
a 10-minute restart, it does worse than compaction on every metric, and without checkpoints
worse than doing nothing. It stays off by default. Adding L2's reservation on top of L3 trades
median wait for tail wait again and is not worth it.

## Class mix: 30% pinned, 40% preemptible, 30% migratable

| defrag.after | defrag.evict | reserveAfter | runs | useful util | alloc util | frag | wait p50 | wait p95 | wait p99 | 8/8 wait p95 | jct p50 | migrations | preemptions | lost GB·h | rejected |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 0 | false | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 0 | false | 7200 | 5 | 74.5% | 90.9% | 0.017 | 2.4h | 7.6h | 9.5h | 11.3h | 3.3h | 0 | 0 | 0 | 0 |
| 600 | false | 0 | 5 | 77.1% | 94.1% | 0.013 | 10m | 3.7h | 8.0h | 9.8h | 57m | 93 | 104 | 92 | 0 |
| 600 | false | 7200 | 5 | 75.4% | 92.0% | 0.013 | 84m | 6.1h | 7.5h | 8.2h | 2.3h | 72 | 95 | 79 | 0 |
| 600 | true | 0 | 5 | 77.7% | 95.1% | 0.011 | 50m | 3.1h | 4.3h | 5.1h | 99m | 603 | 618 | 532 | 0 |
| 600 | true | 7200 | 5 | 76.9% | 94.3% | 0.014 | 96m | 4.3h | 4.8h | 4.8h | 2.5h | 893 | 928 | 793 | 0 |
| 1800 | false | 0 | 5 | 77.2% | 94.2% | 0.013 | 15m | 3.5h | 6.7h | 8.3h | 61m | 61 | 74 | 68 | 0 |
| 1800 | false | 7200 | 5 | 75.3% | 91.9% | 0.013 | 114m | 6.2h | 7.4h | 7.9h | 2.8h | 49 | 50 | 45 | 0 |
| 1800 | true | 0 | 5 | 77.7% | 95.0% | 0.011 | 47m | 3.1h | 4.2h | 4.9h | 96m | 504 | 531 | 459 | 0 |
| 1800 | true | 7200 | 5 | 76.9% | 94.1% | 0.015 | 93m | 4.3h | 4.8h | 4.9h | 2.4h | 786 | 831 | 706 | 0 |
| 7200 | false | 0 | 5 | 77.1% | 94.1% | 0.014 | 16m | 3.5h | 7.6h | 8.8h | 64m | 39 | 44 | 43 | 0 |
| 7200 | false | 7200 | 5 | 75.0% | 91.5% | 0.014 | 2.2h | 6.8h | 8.0h | 8.4h | 3.0h | 25 | 34 | 29 | 0 |
| 7200 | true | 0 | 5 | 77.3% | 94.5% | 0.012 | 52m | 3.4h | 4.4h | 4.8h | 102m | 266 | 286 | 265 | 0 |
| 7200 | true | 7200 | 5 | 76.7% | 93.8% | 0.015 | 102m | 4.4h | 4.9h | 5.0h | 2.6h | 587 | 614 | 575 | 0 |

## Every job migratable

| costs.create | costs.moveGBps | defrag.after | runs | useful util | alloc util | frag | wait p50 | wait p95 | wait p99 | 8/8 wait p95 | jct p50 | migrations | preemptions | lost GB·h | rejected |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 5 | 0.1 | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 5 | 0.1 | 1800 | 5 | 77.2% | 94.4% | 0.011 | 15m | 3.2h | 6.6h | 8.2h | 61m | 208 | 0 | 0 | 0 |
| 5 | 0.5 | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 5 | 0.5 | 1800 | 5 | 77.2% | 94.3% | 0.012 | 13m | 3.5h | 6.2h | 7.6h | 59m | 195 | 0 | 0 | 0 |
| 5 | 2 | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 5 | 2 | 1800 | 5 | 77.3% | 94.3% | 0.012 | 13m | 3.2h | 5.9h | 7.7h | 60m | 200 | 0 | 0 | 0 |
| 5 | 8 | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 5 | 8 | 1800 | 5 | 77.3% | 94.2% | 0.011 | 15m | 3.2h | 6.0h | 7.5h | 61m | 180 | 0 | 0 | 0 |
| 5 | 32 | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 5 | 32 | 1800 | 5 | 77.2% | 94.2% | 0.012 | 16m | 3.3h | 5.8h | 7.2h | 62m | 174 | 0 | 0 | 0 |
| 60 | 0.1 | 0 | 5 | 75.5% | 93.8% | 0.015 | 17m | 6.5h | 17.8h | 20.1h | 68m | 0 | 0 | 0 | 0 |
| 60 | 0.1 | 1800 | 5 | 76.6% | 95.5% | 0.010 | 23m | 4.3h | 7.8h | 9.3h | 72m | 168 | 0 | 0 | 0 |
| 60 | 0.5 | 0 | 5 | 75.5% | 93.8% | 0.015 | 17m | 6.5h | 17.8h | 20.1h | 68m | 0 | 0 | 0 | 0 |
| 60 | 0.5 | 1800 | 5 | 76.7% | 95.4% | 0.009 | 21m | 4.2h | 8.0h | 9.8h | 68m | 176 | 0 | 0 | 0 |
| 60 | 2 | 0 | 5 | 75.5% | 93.8% | 0.015 | 17m | 6.5h | 17.8h | 20.1h | 68m | 0 | 0 | 0 | 0 |
| 60 | 2 | 1800 | 5 | 76.7% | 95.4% | 0.009 | 20m | 4.0h | 8.1h | 10.1h | 69m | 156 | 0 | 0 | 0 |
| 60 | 8 | 0 | 5 | 75.5% | 93.8% | 0.015 | 17m | 6.5h | 17.8h | 20.1h | 68m | 0 | 0 | 0 | 0 |
| 60 | 8 | 1800 | 5 | 76.7% | 95.4% | 0.009 | 21m | 4.1h | 7.2h | 8.5h | 71m | 164 | 0 | 0 | 0 |
| 60 | 32 | 0 | 5 | 75.5% | 93.8% | 0.015 | 17m | 6.5h | 17.8h | 20.1h | 68m | 0 | 0 | 0 | 0 |
| 60 | 32 | 1800 | 5 | 76.7% | 95.4% | 0.010 | 23m | 4.1h | 7.7h | 10.2h | 73m | 159 | 0 | 0 | 0 |

## Every job preemptible

| costs.restart | defrag.after | defrag.evict | workload.synthetic.checkpoint | runs | useful util | alloc util | frag | wait p50 | wait p95 | wait p99 | 8/8 wait p95 | jct p50 | migrations | preemptions | lost GB·h | rejected |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 60 | 0 | false | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 60 | 0 | false | 600 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 60 | 0 | false | 3600 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 60 | 1800 | false | 0 | 5 | 78.1% | 95.4% | 0.010 | 20m | 3.8h | 7.7h | 9.0h | 68m | 0 | 172 | 1249 | 0 |
| 60 | 1800 | false | 600 | 5 | 77.3% | 94.4% | 0.012 | 14m | 3.2h | 5.9h | 7.7h | 61m | 0 | 185 | 122 | 0 |
| 60 | 1800 | false | 3600 | 5 | 77.7% | 94.9% | 0.011 | 16m | 3.3h | 6.4h | 8.5h | 64m | 0 | 188 | 623 | 0 |
| 60 | 1800 | true | 0 | 5 | 78.5% | 97.3% | 0.007 | 8.4h | 16.8h | 18.1h | 17.7h | 9.4h | 0 | 2147 | 9563 | 0 |
| 60 | 1800 | true | 600 | 5 | 77.7% | 95.5% | 0.011 | 102m | 3.9h | 4.5h | 4.7h | 2.5h | 0 | 2071 | 1192 | 0 |
| 60 | 1800 | true | 3600 | 5 | 78.0% | 96.4% | 0.010 | 5.0h | 9.8h | 10.6h | 10.6h | 5.9h | 0 | 2165 | 5075 | 0 |
| 600 | 0 | false | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 600 | 0 | false | 600 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 600 | 0 | false | 3600 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 600 | 1800 | false | 0 | 5 | 78.1% | 95.7% | 0.009 | 28m | 4.0h | 7.6h | 9.5h | 78m | 0 | 155 | 1487 | 0 |
| 600 | 1800 | false | 600 | 5 | 77.3% | 94.7% | 0.011 | 17m | 3.3h | 6.5h | 8.0h | 63m | 0 | 170 | 121 | 0 |
| 600 | 1800 | false | 3600 | 5 | 77.7% | 95.2% | 0.010 | 18m | 3.6h | 7.0h | 8.5h | 67m | 0 | 182 | 649 | 0 |
| 600 | 1800 | true | 0 | 5 | 74.8% | 97.5% | 0.006 | 13.2h | 26.0h | 27.5h | 27.1h | 14.2h | 0 | 2154 | 10153 | 0 |
| 600 | 1800 | true | 600 | 5 | 74.1% | 96.4% | 0.009 | 4.8h | 10.0h | 10.9h | 10.9h | 5.7h | 0 | 2093 | 1241 | 0 |
| 600 | 1800 | true | 3600 | 5 | 74.5% | 97.4% | 0.006 | 8.6h | 17.4h | 18.4h | 18.2h | 9.5h | 0 | 2201 | 5428 | 0 |

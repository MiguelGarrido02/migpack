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
cuts the p95 wait of whole-GPU jobs by 40–60% (16 h to 7–10 h, lower in every seed) and the
overall p99 from 14 h to 6–8 h at every cost swept, and adds up to a point of useful
utilisation. Without L2's reservation it costs 2–17 minutes of median wait in all rows but
one. It moves under 5% of jobs, mostly small ones, so it barely depends on how fast a job moves:

- **Migration** (checkpoint and restore): 0.1 GB/s does as well as 32 GB/s within seed noise
  (8.2 h against 7.2 h, while the seeds of one row range from 3 h to 18 h). Slow instance
  creation (60 s instead of 5 s) adds 4 h to the baseline and 1–3 h to L3.
- **Preemption** (restart from the last checkpoint): with a 10-minute checkpoint it matches
  migration and loses 0.16% of the work; without checkpoints it loses 1.6–1.9%, still cuts the
  tail but doubles the median wait.

Migration is worth keeping but not needed for the gain, so Phase 3 starts with preemption.

**Eviction** (`defrag.evict`) also sends jobs with nowhere to go back to the queue, as long as
they are smaller in total than the request. It cuts the whole-GPU p95 to about 5 h, but moves
11–37% of jobs and raises the median JCT from 1 h to 1.6–2.6 h. With long or no checkpoints, or
a 10-minute restart, it does worse than compaction on every wait and on useful utilisation, and
without checkpoints worse than doing nothing: it redoes an eighth of the work. It stays off by
default. Adding L2's reservation on top of L3 trades median wait for tail wait again and is not
worth it.

## Class mix: 30% pinned, 40% preemptible, 30% migratable

| defrag.after | defrag.evict | reserveAfter | runs | useful util | alloc util | frag | wait p50 | wait p95 | wait p99 | 8/8 wait p95 | jct p50 | migrations | preemptions | lost GB·h | rejected |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 0 | false | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 0 | false | 7200 | 5 | 74.5% | 90.9% | 0.017 | 2.4h | 7.6h | 9.5h | 11.3h | 3.3h | 0 | 0 | 0 | 0 |
| 600 | false | 0 | 5 | 77.1% | 94.1% | 0.013 | 10m | 3.7h | 8.0h | 9.8h | 57m | 93 | 104 | 92 | 0 |
| 600 | false | 7200 | 5 | 75.3% | 92.0% | 0.013 | 84m | 6.1h | 7.5h | 8.2h | 2.3h | 72 | 95 | 79 | 0 |
| 600 | true | 0 | 5 | 77.3% | 95.2% | 0.011 | 50m | 3.0h | 3.9h | 4.5h | 96m | 617 | 639 | 540 | 0 |
| 600 | true | 7200 | 5 | 76.1% | 94.3% | 0.015 | 102m | 4.3h | 4.8h | 4.8h | 2.6h | 887 | 940 | 801 | 0 |
| 1800 | false | 0 | 5 | 77.2% | 94.2% | 0.013 | 15m | 3.5h | 6.7h | 8.3h | 61m | 61 | 74 | 68 | 0 |
| 1800 | false | 7200 | 5 | 75.3% | 91.9% | 0.013 | 114m | 6.2h | 7.4h | 7.9h | 2.8h | 49 | 50 | 45 | 0 |
| 1800 | true | 0 | 5 | 77.2% | 95.0% | 0.011 | 47m | 3.1h | 4.2h | 4.9h | 96m | 504 | 531 | 459 | 0 |
| 1800 | true | 7200 | 5 | 76.2% | 94.1% | 0.015 | 93m | 4.3h | 4.8h | 4.9h | 2.4h | 786 | 831 | 706 | 0 |
| 7200 | false | 0 | 5 | 77.1% | 94.1% | 0.014 | 16m | 3.5h | 7.6h | 8.8h | 64m | 39 | 44 | 43 | 0 |
| 7200 | false | 7200 | 5 | 75.0% | 91.5% | 0.014 | 2.2h | 6.8h | 8.0h | 8.4h | 3.0h | 25 | 34 | 29 | 0 |
| 7200 | true | 0 | 5 | 77.1% | 94.5% | 0.013 | 52m | 3.4h | 4.4h | 4.9h | 102m | 263 | 274 | 258 | 0 |
| 7200 | true | 7200 | 5 | 76.1% | 93.8% | 0.016 | 102m | 4.5h | 5.0h | 5.1h | 2.6h | 589 | 619 | 579 | 0 |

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
| 60 | 0.1 | 1800 | 5 | 76.6% | 95.4% | 0.010 | 22m | 4.4h | 7.9h | 9.6h | 71m | 163 | 0 | 0 | 0 |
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
| 60 | 1800 | false | 0 | 5 | 76.9% | 95.4% | 0.010 | 20m | 3.8h | 7.7h | 9.0h | 68m | 0 | 172 | 1249 | 0 |
| 60 | 1800 | false | 600 | 5 | 77.2% | 94.4% | 0.012 | 14m | 3.2h | 5.9h | 7.7h | 61m | 0 | 185 | 122 | 0 |
| 60 | 1800 | false | 3600 | 5 | 77.2% | 95.0% | 0.011 | 16m | 3.1h | 6.3h | 8.0h | 63m | 0 | 185 | 605 | 0 |
| 60 | 1800 | true | 0 | 5 | 69.7% | 97.1% | 0.007 | 8.1h | 16.7h | 18.0h | 17.9h | 8.9h | 0 | 2092 | 9466 | 0 |
| 60 | 1800 | true | 600 | 5 | 76.5% | 95.5% | 0.011 | 102m | 3.9h | 4.5h | 4.7h | 2.5h | 0 | 2071 | 1192 | 0 |
| 60 | 1800 | true | 3600 | 5 | 73.2% | 96.5% | 0.010 | 4.8h | 9.6h | 10.4h | 10.4h | 5.7h | 0 | 2163 | 5026 | 0 |
| 600 | 0 | false | 0 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 600 | 0 | false | 600 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 600 | 0 | false | 3600 | 5 | 76.2% | 93.0% | 0.019 | 11m | 5.5h | 13.8h | 16.1h | 60m | 0 | 0 | 0 | 0 |
| 600 | 1800 | false | 0 | 5 | 76.7% | 95.6% | 0.009 | 28m | 4.1h | 8.0h | 9.7h | 76m | 0 | 151 | 1435 | 0 |
| 600 | 1800 | false | 600 | 5 | 77.2% | 94.7% | 0.011 | 17m | 3.3h | 6.5h | 8.0h | 63m | 0 | 170 | 121 | 0 |
| 600 | 1800 | false | 3600 | 5 | 77.1% | 95.2% | 0.010 | 17m | 3.6h | 7.0h | 8.4h | 66m | 0 | 180 | 641 | 0 |
| 600 | 1800 | true | 0 | 5 | 65.8% | 97.4% | 0.006 | 13.3h | 26.5h | 27.9h | 27.5h | 14.3h | 0 | 2175 | 10279 | 0 |
| 600 | 1800 | true | 600 | 5 | 72.9% | 96.4% | 0.009 | 4.9h | 10.0h | 10.9h | 10.9h | 5.9h | 0 | 2100 | 1253 | 0 |
| 600 | 1800 | true | 3600 | 5 | 69.5% | 97.4% | 0.006 | 8.6h | 17.4h | 18.4h | 18.2h | 9.5h | 0 | 2201 | 5428 | 0 |

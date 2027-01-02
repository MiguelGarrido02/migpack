package sim

import (
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MiguelGarrido02/migpack/internal/trace"
)

func h100s(n int) Config {
	return Config{Cluster: []Pool{{"h100", n}}}
}

func run(t *testing.T, cfg Config, jobs []trace.Job) Result {
	t.Helper()
	r, err := Run(cfg, jobs)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestSingleJob(t *testing.T) {
	cfg := h100s(1)
	cfg.Costs = Costs{Create: 5, Destroy: 2}
	r := run(t, cfg, []trace.Job{{ID: "a", Duration: 100, MemoryGB: 40}})
	if r.Completed != 1 || r.Wait.Max != 0 || !near(r.JCT.Max, 105) || !near(r.Makespan, 105) {
		t.Errorf("%+v", r)
	}
}

// Two whole-GPU jobs on one GPU: the second waits for the first to run and its instance to go.
func TestQueueingIncludesCreateAndDestroy(t *testing.T) {
	cfg := h100s(1)
	cfg.Costs = Costs{Create: 5, Destroy: 2}
	r := run(t, cfg, []trace.Job{{ID: "a", Duration: 100, MemoryGB: 80}, {ID: "b", Duration: 100, MemoryGB: 80}})
	if !near(r.Wait.Max, 107) || !near(r.Makespan, 212) {
		t.Errorf("wait %v makespan %v", r.Wait.Max, r.Makespan)
	}
}

func TestUtilisation(t *testing.T) {
	// Over [0, 100]: a 30 GB job in a 40 GB instance on a 160 GB cluster for the whole window.
	jobs := []trace.Job{{ID: "a", Duration: 1000, MemoryGB: 30}, {ID: "b", Arrival: 100, Duration: 1, MemoryGB: 80}}
	r := run(t, h100s(2), jobs)
	if !near(r.UsefulUtil, 30.0/160) || !near(r.AllocUtil, 40.0/160) {
		t.Errorf("useful %v alloc %v", r.UsefulUtil, r.AllocUtil)
	}
}

func TestRejectsWhatNoGPUCanHold(t *testing.T) {
	r := run(t, h100s(2), []trace.Job{{ID: "a", MemoryGB: 81, Duration: 1}, {ID: "b", MemoryGB: 1, Duration: 1}})
	if r.Rejected != 1 || r.Completed != 1 {
		t.Errorf("%+v", r)
	}
}

func TestSimultaneousAndZeroLengthJobs(t *testing.T) {
	var jobs []trace.Job
	for i := range 20 {
		jobs = append(jobs, trace.Job{ID: string(rune('a' + i)), MemoryGB: 10})
	}
	r := run(t, h100s(1), jobs)
	if r.Completed != 20 || r.Makespan != 0 {
		t.Errorf("%+v", r)
	}
}

func TestRejectsUnsortedJobs(t *testing.T) {
	if _, err := Run(h100s(1), []trace.Job{{Arrival: 2, MemoryGB: 1}, {Arrival: 1, MemoryGB: 1}}); err == nil {
		t.Error("accepted unsorted jobs")
	}
}

// NaN times used to stop the event loop from advancing, so Run never returned.
func TestRejectsNonFiniteTimes(t *testing.T) {
	bad := [][]trace.Job{
		{{ID: "a", Arrival: math.NaN(), Duration: 1, MemoryGB: 1}},
		{{ID: "a", Duration: math.NaN(), MemoryGB: 1}},
		{{ID: "a", Duration: math.Inf(1), MemoryGB: 1}},
		{{ID: "a", Duration: -1, MemoryGB: 1}},
		{{ID: "a", Duration: 1, MemoryGB: math.NaN()}},
	}
	for _, jobs := range bad {
		if _, err := Run(h100s(1), jobs); err == nil {
			t.Errorf("accepted %+v", jobs[0])
		}
	}
	cfg := h100s(1)
	cfg.Costs = Costs{Create: math.MaxFloat64, Destroy: math.MaxFloat64}
	if _, err := Run(cfg, []trace.Job{{ID: "a", Duration: 1, MemoryGB: 1}}); err == nil {
		t.Error("accepted a run whose clock overflows")
	}
}

func TestConfigValidation(t *testing.T) {
	bad := []Config{
		{},
		{Cluster: []Pool{{"t4", 1}}},
		{Cluster: []Pool{{"h100", 0}}},
		{Cluster: []Pool{{"h100", 1}}, Placement: "worst"},
		{Cluster: []Pool{{"h100", 1}}, Costs: Costs{Create: -1}},
		{Cluster: []Pool{{"h100", 1}}, Costs: Costs{Destroy: math.NaN()}},
		{Cluster: []Pool{{"h100", 1}}, Defrag: Defrag{After: 1}},
	}
	for _, c := range bad {
		if _, err := Run(c, nil); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}

func synthetic(seed uint64, load float64) Config {
	cfg := h100s(4)
	cfg.Seed = seed
	cfg.Workload.Synthetic = &trace.Synthetic{
		Jobs: 2000, Load: load, Median: 600, Sigma: 1,
		MemoryGB: []trace.Weighted{{Value: 5, Weight: 3}, {Value: 20, Weight: 2}, {Value: 40, Weight: 1}, {Value: 80, Weight: 1}},
	}
	return cfg
}

func TestDeterministicAndBounded(t *testing.T) {
	for _, pol := range []string{"firstfit", "bestfit", "minfrag", "maxreach"} {
		cfg := synthetic(7, 0.9)
		cfg.Placement, cfg.ReserveAfter, cfg.Costs = pol, 600, Costs{Create: 3, Destroy: 1}
		jobs, err := cfg.Jobs("")
		if err != nil {
			t.Fatal(err)
		}
		a, b := run(t, cfg, jobs), run(t, cfg, jobs)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("%s: two runs differ", pol)
		}
		if a.Completed != a.Jobs || a.UsefulUtil <= 0 || a.UsefulUtil > a.AllocUtil || a.AllocUtil > 1 || a.Frag < 0 || a.Frag > 1 {
			t.Errorf("%s: %+v", pol, a)
		}
	}
}

// Over a long run, requested memory in use approaches the offered load when there is headroom.
func TestSyntheticLoadIsWhatWasAskedFor(t *testing.T) {
	cfg := synthetic(3, 0.3)
	cfg.Workload.Synthetic.Jobs = 20000
	jobs, err := cfg.Jobs("")
	if err != nil {
		t.Fatal(err)
	}
	if r := run(t, cfg, jobs); math.Abs(r.UsefulUtil-0.3) > 0.03 {
		t.Errorf("useful utilisation %v for a 0.3 load", r.UsefulUtil)
	}
}

func TestJobsFromFile(t *testing.T) {
	dir := t.TempDir()
	csv := "id,arrival,duration,memory_gb,min_sm,class,checkpoint\n" +
		"a,100,10,5,0,pinned,0\nb,300,5000,5,0,preemptible,60\nc,200,10,5,0,pinned,0\n"
	if err := os.WriteFile(filepath.Join(dir, "t.csv"), []byte(csv), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := h100s(1)
	cfg.Workload = Workload{File: "t.csv", TimeScale: 2, MaxDuration: 1000}
	jobs, err := cfg.Jobs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].ID != "a" || jobs[0].Arrival != 0 || jobs[1].ID != "c" || jobs[1].Arrival != 200 {
		t.Errorf("%+v", jobs)
	}
	cfg.Workload.File = filepath.Join(dir, "t.csv")
	if _, err := cfg.Jobs("elsewhere"); err != nil {
		t.Errorf("absolute path: %v", err)
	}
	cfg.Workload.Synthetic = &trace.Synthetic{}
	if _, err := cfg.Jobs(dir); err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("both sources: %v", err)
	}
}

// A whole-GPU job arrives behind a stream of small preemptible ones. L3 evicts them.
func TestDefragStartsTheStarvingJob(t *testing.T) {
	var jobs []trace.Job
	for i := range 7 {
		jobs = append(jobs, trace.Job{ID: string(rune('a' + i)), Arrival: float64(i), Duration: 1000, MemoryGB: 10, Class: 1, Checkpoint: 100})
	}
	jobs = append(jobs, trace.Job{ID: "big", Arrival: 10, Duration: 50, MemoryGB: 80})
	cfg := h100s(1)
	cfg.Costs = Costs{Restart: 5}
	base := run(t, cfg, jobs)
	cfg.Defrag = Defrag{After: 60, MaxMoves: 1, Evict: true}
	r := run(t, cfg, jobs)
	if base.Defrags != 0 || r.Defrags != 1 || r.Preemptions != 7 || r.Requeues != 7 || r.Completed != 8 {
		t.Fatalf("base %+v\ndefrag %+v", base, r)
	}
	if r.WaitBySize["8/8"].Max != 60 || base.WaitBySize["8/8"].Max <= 900 {
		t.Errorf("big job waited %v with L3, %v without", r.WaitBySize["8/8"].Max, base.WaitBySize["8/8"].Max)
	}
	// Each small job had run 60-ish seconds, under its 100 s checkpoint interval: all of it is lost.
	if r.LostWork != 10*(70+69+68+67+66+65+64) {
		t.Errorf("lost work %v", r.LostWork)
	}
}

// GPU 1 holds small (movable) and b; GPU 0 is full apart from a 1g hole. half fits GPU 1 only
// once small moves into that hole.
func TestDefragMigratesWithoutLosingWork(t *testing.T) {
	jobs := []trace.Job{
		{ID: "filler", Duration: 3, MemoryGB: 80},
		{ID: "small", Arrival: 1, Duration: 1000, MemoryGB: 10, Class: 2},
		{ID: "b", Arrival: 2, Duration: 100, MemoryGB: 40},
		{ID: "a", Arrival: 10, Duration: 100, MemoryGB: 40},
		{ID: "p1", Arrival: 11, Duration: 100, MemoryGB: 10},
		{ID: "p2", Arrival: 12, Duration: 100, MemoryGB: 10},
		{ID: "half", Arrival: 13, Duration: 10, MemoryGB: 40},
	}
	cfg := h100s(2)
	cfg.Costs = Costs{MoveGBps: 10, Create: 3}
	cfg.Defrag = Defrag{After: 5, MaxMoves: 1}
	r := run(t, cfg, jobs)
	if r.Migrations != 1 || r.Preemptions+r.Requeues != 0 || r.LostWork != 0 || r.MoveCost != 40 || r.Completed != 7 {
		t.Fatalf("%+v", r)
	}
	// Moved at t=18 after 14 s of work, small resumes at 18 + max(1, 3) + 1 and ends at 1008.
	if !near(r.JCT.Max, 1007) || r.WaitBySize["4/8"].Max != 6 {
		t.Errorf("jct %+v wait %+v", r.JCT, r.WaitBySize["4/8"])
	}
}

func TestDefragRandomInvariants(t *testing.T) {
	for seed := range uint64(20) {
		cfg := synthetic(seed, 1.1)
		cfg.Workload.Synthetic.Classes = map[string]float64{"pinned": 1, "preemptible": 1, "migratable": 1}
		cfg.Workload.Synthetic.Checkpoint = 300
		cfg.Costs = Costs{Create: 2, Destroy: 1, MoveGBps: 2, Restart: 30}
		cfg.Defrag = Defrag{After: 600, Cooldown: float64(seed * 10), MaxMoves: 1 + int(seed%3), Evict: seed%2 == 0}
		cfg.Placement = []string{"firstfit", "bestfit", "minfrag", "maxreach"}[seed%4]
		jobs, err := cfg.Jobs("")
		if err != nil {
			t.Fatal(err)
		}
		r := run(t, cfg, jobs)
		if r.Completed != r.Jobs || r.UsefulUtil > r.AllocUtil || r.AllocUtil > 1 {
			t.Fatalf("seed %d: %+v", seed, r)
		}
		if r.MaxMoves > cfg.Defrag.MaxMoves {
			t.Errorf("seed %d: a job moved %d times", seed, r.MaxMoves)
		}
		if again := run(t, cfg, jobs); !reflect.DeepEqual(r, again) {
			t.Fatalf("seed %d: not deterministic", seed)
		}
	}
}

// (20.1 + 60) - 20.1 < 60 and (80.1 + 30.1) - 80.1 < 30.1 in floating point: the wake-ups at
// those times must still find the thresholds crossed.
func TestDefragWakesUpAtTheThreshold(t *testing.T) {
	var jobs []trace.Job
	for i := range 14 {
		jobs = append(jobs, trace.Job{ID: string(rune('a' + i)), Arrival: float64(i), Duration: 1000, MemoryGB: 10, Class: 1, Checkpoint: 100})
	}
	jobs = append(jobs, trace.Job{ID: "big1", Arrival: 20.1, Duration: 50, MemoryGB: 80}, trace.Job{ID: "big2", Arrival: 20.1, Duration: 50, MemoryGB: 80})
	cfg := h100s(2)
	cfg.Defrag = Defrag{After: 60, Cooldown: 30.1, MaxMoves: 1, Evict: true}
	r := run(t, cfg, jobs)
	if w := r.WaitBySize["8/8"]; r.Defrags != 2 || !near(w.P50, 60) || !near(w.Max, 90.1) {
		t.Errorf("defrags %d, whole-GPU waits %+v", r.Defrags, w)
	}
}

// Over [0, 100] on 80 GB: a runs 11 s, is evicted without a checkpoint, and runs again from 61 s;
// big runs from 11 s to 61 s. The first 11 s of a count as allocated but not as useful.
func TestUsefulUtilExcludesLostWork(t *testing.T) {
	jobs := []trace.Job{
		{ID: "a", Duration: 1000, MemoryGB: 40, Class: 1},
		{ID: "big", Arrival: 1, Duration: 50, MemoryGB: 80},
		{ID: "c", Arrival: 100, Duration: 1, MemoryGB: 1},
	}
	cfg := h100s(1)
	cfg.Defrag = Defrag{After: 10, MaxMoves: 1, Evict: true}
	r := run(t, cfg, jobs)
	if r.LostWork != 11*40 || !near(r.UsefulUtil, (50*80+39*40)/8000.0) || !near(r.AllocUtil, (11*40+50*80+39*40)/8000.0) {
		t.Errorf("lost %v useful %v alloc %v", r.LostWork, r.UsefulUtil, r.AllocUtil)
	}
}

// m is evicted at 11 s and its 400 s checkpoint is written by 411 s. GPU 1 frees at 30 s, but the
// restore can only start once the checkpoint exists: m ends at 411 + 400 + 9989 s.
func TestRestoreWaitsForTheCheckpoint(t *testing.T) {
	jobs := []trace.Job{
		{ID: "m", Duration: 10000, MemoryGB: 40, Class: 2},
		{ID: "x", Duration: 30, MemoryGB: 80},
		{ID: "big", Arrival: 1, Duration: 50, MemoryGB: 80},
	}
	cfg := h100s(2)
	cfg.Costs = Costs{MoveGBps: 0.1}
	cfg.Defrag = Defrag{After: 10, MaxMoves: 1, Evict: true}
	r := run(t, cfg, jobs)
	if r.Requeues != 1 || !near(r.Makespan, 10800) {
		t.Errorf("requeues %d, makespan %v", r.Requeues, r.Makespan)
	}
}

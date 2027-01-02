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

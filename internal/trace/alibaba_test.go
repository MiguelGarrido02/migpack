package trace

import (
	"math"
	"strings"
	"testing"

	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

// Real rows from openb_pod_list_default.csv, shuffled, plus two made-up invalid ones at the end.
const alibabaFixture = `name,cpu_milli,memory_mib,num_gpu,gpu_milli,gpu_spec,qos,pod_phase,creation_time,deletion_time,scheduled_time
openb-pod-0033,3152,5600,1,1000,,BE,Failed,9965463,9965645,9965463
openb-pod-0001,6000,12288,1,460,,LS,Running,427061,12902960,427061
openb-pod-0005,20000,65536,0,0,,LS,Running,2759674,12902960,2759676
openb-pod-0136,12000,24576,1,1000,,Burstable,Failed,10037976,10041389,10037976
openb-pod-0006,4000,16384,1,1000,,LS,Running,3019330,11815163,3019331
openb-pod-0017,88000,327680,8,1000,,Burstable,Succeeded,9437497,10769854,9437497
openb-pod-0061,11908,47104,1,1000,,BE,Pending,10001278,10001403,
openb-pod-0022,4000,15258,1,220,,BE,Running,9679175,9973826,9679175
made-up-milli,1000,1024,1,1200,,LS,Running,500000,600000,500000
made-up-instant,1000,1024,1,500,,LS,Failed,500000,500000,500000
`

func TestReadAlibaba2023(t *testing.T) {
	jobs, st, err := ReadAlibaba2023(strings.NewReader(alibabaFixture), 80)
	if err != nil {
		t.Fatal(err)
	}
	want := []Job{
		{ID: "openb-pod-0001", Arrival: 0, Duration: 12475899, MemoryGB: 36.8, Class: planner.Pinned},
		{ID: "openb-pod-0006", Arrival: 2592269, Duration: 8795832, MemoryGB: 80, Class: planner.Pinned},
		{ID: "openb-pod-0022", Arrival: 9252114, Duration: 294651, MemoryGB: 17.6, Class: planner.Preemptible},
		{ID: "openb-pod-0033", Arrival: 9538402, Duration: 182, MemoryGB: 80, Class: planner.Preemptible},
		{ID: "openb-pod-0136", Arrival: 9610915, Duration: 3413, MemoryGB: 80, Class: planner.Pinned},
	}
	if len(jobs) != len(want) {
		t.Fatalf("got %d jobs, want %d: %+v", len(jobs), len(want), jobs)
	}
	for i, w := range want {
		g := jobs[i]
		if g.ID != w.ID || g.Arrival != w.Arrival || g.Duration != w.Duration || g.Class != w.Class ||
			math.Abs(g.MemoryGB-w.MemoryGB) > 1e-9 {
			t.Errorf("job %d = %+v, want %+v", i, g, w)
		}
	}
	wantStats := AlibabaStats{Rows: 10, Kept: 5, NoGPU: 1, MultiGPU: 1, NeverScheduled: 1, Invalid: 2, Censored: 1}
	if st != wantStats {
		t.Errorf("stats = %+v, want %+v", st, wantStats)
	}
}

func TestReadAlibaba2023Errors(t *testing.T) {
	head := "name,num_gpu,gpu_milli,qos,creation_time,deletion_time,scheduled_time\n"
	cases := map[string]struct {
		csv string
		mem float64
	}{
		"no memory":      {head, 0},
		"NaN memory":     {head, math.NaN()},
		"NaN time":       {head + "p,1,500,LS,NaN,10,0\n", 80},
		"infinite time":  {head + "p,1,500,LS,0,+Inf,0\n", 80},
		"missing column": {"name,num_gpu,gpu_milli,qos,creation_time,deletion_time\n", 80},
		"bad number":     {head + "p,1,500,LS,abc,10,0\n", 80},
		"short row":      {head + "p,1,500\n", 80},
		"empty":          {"", 80},
	}
	for name, c := range cases {
		if _, _, err := ReadAlibaba2023(strings.NewReader(c.csv), c.mem); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestAlibabaRoundTripsThroughCSV(t *testing.T) {
	jobs, _, err := ReadAlibaba2023(strings.NewReader(alibabaFixture), 80)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := WriteCSV(&b, jobs); err != nil {
		t.Fatal(err)
	}
	back, err := ReadCSV(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	for i := range jobs {
		if back[i] != jobs[i] {
			t.Errorf("job %d: %+v != %+v", i, back[i], jobs[i])
		}
	}
}

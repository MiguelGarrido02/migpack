package trace

import (
	"bytes"
	"math"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

func TestCSVRoundTrip(t *testing.T) {
	jobs := []Job{
		{ID: "a", Arrival: 0, Duration: 1.5, MemoryGB: 7.25, Class: planner.Pinned},
		{ID: "b,with comma", Arrival: 3e6, Duration: 60, MemoryGB: 80, MinSM: 2, Class: planner.Migratable, Checkpoint: 30},
	}
	var buf bytes.Buffer
	if err := WriteCSV(&buf, jobs); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCSV(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, jobs) {
		t.Errorf("%+v", got)
	}
}

func TestReadCSVRejectsBadRows(t *testing.T) {
	head := "id,arrival,duration,memory_gb,min_sm,class,checkpoint\n"
	for _, row := range []string{
		"a,-1,1,1,0,pinned,0", "a,0,NaN,1,0,pinned,0", "a,0,1,0,0,pinned,0",
		"a,0,1,1,0,gold,0", "a,0,1,1,0,pinned", "a,0,+Inf,1,0,pinned,0",
		"a,0,1,1,2.5,pinned,0", "a,0,1,1,1e19,pinned,0", // 1e19 used to become MaxInt64 on arm64, MinInt64 on amd64
	} {
		if _, err := ReadCSV(strings.NewReader(head + row + "\n")); err == nil {
			t.Errorf("accepted %q", row)
		}
	}
	if _, err := ReadCSV(strings.NewReader("a,b,c,d,e,f,g\n")); err == nil {
		t.Error("accepted a wrong header")
	}
}

func TestSyntheticMatchesItsParameters(t *testing.T) {
	s := Synthetic{
		Jobs: 50000, Load: 0.8, Median: 100, Sigma: 0.5,
		MemoryGB: []Weighted{{10, 1}, {40, 1}},
		Classes:  map[string]float64{"pinned": 1, "preemptible": 3},
	}
	jobs, err := s.Generate(rand.New(rand.NewPCG(1, 1)), 640)
	if err != nil {
		t.Fatal(err)
	}
	var work, preempt float64
	for _, j := range jobs {
		work += j.MemoryGB * j.Duration
		if j.Class == planner.Preemptible {
			preempt++
		}
	}
	if load := work / (jobs[len(jobs)-1].Arrival * 640); math.Abs(load-0.8) > 0.03 {
		t.Errorf("offered load %v", load)
	}
	if f := preempt / float64(len(jobs)); math.Abs(f-0.75) > 0.01 {
		t.Errorf("preemptible fraction %v", f)
	}
}

func TestSyntheticRejectsNonsense(t *testing.T) {
	good := Synthetic{Jobs: 1, Load: 1, Median: 1, MemoryGB: []Weighted{{10, 1}}}
	bad := []func(*Synthetic){
		func(s *Synthetic) { s.Jobs = 0 },
		func(s *Synthetic) { s.Load = 0 },
		func(s *Synthetic) { s.MemoryGB = nil },
		func(s *Synthetic) { s.MemoryGB = []Weighted{{10, 0}} },
		func(s *Synthetic) { s.MemoryGB = []Weighted{{-1, 1}} },
		func(s *Synthetic) { s.Classes = map[string]float64{"gold": 1} },
		func(s *Synthetic) { s.Classes = map[string]float64{"pinned": -1, "preemptible": 2} },
		func(s *Synthetic) { s.Classes = map[string]float64{"pinned": 0} },
		func(s *Synthetic) { s.Sigma = 40 },
		func(s *Synthetic) { s.MemoryGB = []Weighted{{1e308, 1e308}, {1e308, 1e308}} },
	}
	for i, f := range bad {
		s := good
		f(&s)
		if _, err := s.Generate(rand.New(rand.NewPCG(1, 1)), 80); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

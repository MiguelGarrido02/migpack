package sim

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/MiguelGarrido02/migpack/internal/trace"
	"github.com/MiguelGarrido02/migpack/pkg/geometry"
	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

// check asserts what must hold between any two steps of the engine.
func check(t *testing.T, e *engine) {
	t.Helper()
	var alloc, inUse, frag float64
	for g, gp := range e.gpus {
		var mem, sm uint8
		for _, in := range gp.insts {
			p := gp.model.Profiles[in.profile]
			if !slices.Contains(p.Starts, in.start) || mem&p.Mask(in.start) != 0 {
				t.Fatalf("t=%v gpu %d: %s at %d is no placement or overlaps", e.now, g, p.Name, in.start)
			}
			mem |= p.Mask(in.start)
			sm += uint8(p.SMSlices)
			alloc += p.MemoryGB
			if in.phase == running {
				inUse += e.jobs[in.job].MemoryGB
			}
			if (in.job < 0) != (in.phase == destroying) {
				t.Fatalf("t=%v gpu %d: instance of job %d in phase %d", e.now, g, in.job, in.phase)
			}
		}
		if sm > geometry.SMSlices || (geometry.State{Mem: mem, SM: sm}) != gp.state {
			t.Fatalf("t=%v gpu %d: state %+v, instances make %08b and %d SMs", e.now, g, gp.state, mem, sm)
		}
		frag += gp.model.FragCost(gp.state)
	}
	if math.Abs(alloc-e.allocGB) > 1e-6 || math.Abs(inUse-e.runningGB) > 1e-6 || math.Abs(frag-e.fragSum) > 1e-6 {
		t.Fatalf("t=%v: allocated %v/%v, in use %v/%v, frag %v/%v", e.now, alloc, e.allocGB, inUse, e.runningGB, frag, e.fragSum)
	}
	for _, j := range e.jobs {
		if j.complete && math.Abs(j.finished-j.Arrival-j.waited-e.cfg.Costs.Create-j.Duration) > 1e-6 {
			t.Fatalf("job %s: JCT %v is not wait %v + create + duration %v", j.ID, j.finished-j.Arrival, j.waited, j.Duration)
		}
	}
	// Without reservations the queue keeps only what fits nowhere right now.
	if e.cl.replan.ReserveAfter == 0 {
		states := make([]geometry.State, len(e.gpus))
		for i, g := range e.gpus {
			states[i] = g.state
		}
		for _, ji := range e.queue {
			j := e.jobs[ji]
			if p, ok := planner.Place(states, e.cl.models, planner.Request{MemoryGB: j.MemoryGB, MinSM: j.MinSM}, planner.FirstFit, nil); ok {
				t.Fatalf("t=%v: job %s waits although it fits at %+v", e.now, j.ID, p)
			}
		}
	}
}

func randomCase(r *rand.Rand) (Config, []trace.Job) {
	names := geometry.Names()
	var cfg Config
	for range 1 + r.IntN(3) {
		cfg.Cluster = append(cfg.Cluster, Pool{names[r.IntN(len(names))], 1 + r.IntN(3)})
	}
	cfg.Placement = []string{"firstfit", "bestfit", "minfrag", "maxreach"}[r.IntN(4)]
	cfg.Order = []string{"fifo", "largest"}[r.IntN(2)]
	if r.IntN(2) == 0 {
		cfg.ReserveAfter = float64(r.IntN(200))
	}
	cfg.Costs = Costs{Create: float64(r.IntN(3)) * r.Float64() * 10, Destroy: float64(r.IntN(3)) * r.Float64() * 10}
	sizes := []float64{0.5, 5, 9.99, 10, 17, 20, 23, 35, 40, 45, 70.5, 71, 80, 90, 141, 180, 200}
	var jobs []trace.Job
	t := 0.0
	for i := range r.IntN(200) {
		if r.IntN(3) > 0 {
			t += math.Round(r.ExpFloat64()*20) / 2
		}
		d := 0.0
		if r.IntN(10) > 0 {
			d = math.Round(r.ExpFloat64() * 100)
		}
		jobs = append(jobs, trace.Job{
			ID: fmt.Sprint(i), Arrival: t, Duration: d,
			MemoryGB: sizes[r.IntN(len(sizes))], MinSM: r.IntN(9) * r.IntN(2),
		})
	}
	return cfg, jobs
}

// Mixed clusters, every policy, reservations, zero costs, simultaneous arrivals, zero-length
// jobs and jobs that fit nowhere.
func TestInvariantsOnRandomWorkloads(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 12))
	for i := range 200 {
		cfg, jobs := randomCase(r)
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			var last *engine
			res, err := simulate(cfg, jobs, func(e *engine) { check(t, e); last = e })
			if err != nil {
				t.Fatal(err)
			}
			if again, _ := Run(cfg, jobs); !reflect.DeepEqual(res, again) {
				t.Fatal("two runs differ")
			}
			if res.Completed+res.Rejected != res.Jobs {
				t.Fatalf("%d completed + %d rejected of %d", res.Completed, res.Rejected, res.Jobs)
			}
			if last != nil {
				for g, gp := range last.gpus {
					if len(gp.insts) > 0 || gp.state != (geometry.State{}) {
						t.Fatalf("gpu %d not empty at the end", g)
					}
				}
			}
			const eps = 1e-9
			if res.UsefulUtil < 0 || res.UsefulUtil > res.AllocUtil+eps || res.Frag < -eps || res.Frag > 1+eps {
				t.Fatalf("useful %v alloc %v frag %v", res.UsefulUtil, res.AllocUtil, res.Frag)
			}
			if res.Wait.N > 0 && res.Wait.Max < 0 {
				t.Fatalf("negative wait: %+v", res.Wait)
			}
		})
	}
}

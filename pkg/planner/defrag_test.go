package planner

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/MiguelGarrido02/migpack/pkg/geometry"
)

func with(c Cluster, g, i int, f func(*Instance)) Cluster {
	f(&c[g].Instances[i])
	return c
}

func TestDefragEvictsPreemptible(t *testing.T) {
	c := cluster(t, "h100", []string{"1g.10gb@3"})
	c = with(c, 0, 0, func(in *Instance) { in.Class, in.MemoryGB, in.Lost = Preemptible, 5, 100 })
	plan, ok := Defrag{Evict: true, Costs: Costs{Restart: 20}}.Plan(c, Request{MemoryGB: 80})
	if !ok || len(plan.Moves) != 1 || plan.Moves[0].To != nil || plan.Cost != 600 || c.name(plan.Target) != "7g.80gb@0" {
		t.Fatalf("%+v %v", plan, ok)
	}
	if _, ok := (Defrag{Evict: true, MaxCost: 599, Costs: Costs{Restart: 20}}).Plan(c, Request{MemoryGB: 80}); ok {
		t.Error("plan over MaxCost")
	}
	if _, ok := (Defrag{Costs: Costs{Restart: 20}}).Plan(c, Request{MemoryGB: 80}); ok {
		t.Error("evicted without Evict")
	}
}

// Evicting 40 GB of work to start 40 GB would let evictions cascade.
func TestDefragEvictsLessThanItGains(t *testing.T) {
	for gb, want := range map[float64]bool{39: true, 40: false} {
		c := cluster(t, "h100", []string{"4g.40gb@0", "3g.40gb@4"})
		c = with(c, 0, 0, func(in *Instance) { in.Class, in.MemoryGB = Preemptible, gb })
		if _, ok := (Defrag{Evict: true}).Plan(c, Request{MemoryGB: 40}); ok != want {
			t.Errorf("evicting %v GB for 40 GB: %v", gb, ok)
		}
	}
}

func TestDefragNeverMovesPinnedBusyOrTiredJobs(t *testing.T) {
	for name, f := range map[string]func(*Instance){
		"pinned":     func(in *Instance) { in.Class = Pinned },
		"busy":       func(in *Instance) { in.Class, in.Busy = Preemptible, true },
		"tired":      func(in *Instance) { in.Class, in.Moves = Preemptible, 2 },
		"no network": func(in *Instance) { in.Class = Migratable },
	} {
		c := with(cluster(t, "h100", []string{"1g.10gb@3"}), 0, 0, f)
		if _, ok := (Defrag{MaxMoves: 2, Evict: true}).Plan(c, Request{MemoryGB: 80}); ok {
			t.Errorf("%s job moved", name)
		}
	}
}

// Migrating the 10 GB job costs (max(1 s, 5 s) + 1 s) × 10 GB; evicting the other loses 1000 s.
func TestDefragPicksTheCheapestPlan(t *testing.T) {
	c := cluster(t, "h100", []string{"1g.10gb@0", "1g.10gb@5"}, []string{"3g.40gb@0", "1g.10gb@4"})
	c = with(c, 0, 0, func(in *Instance) { in.Class, in.MemoryGB = Migratable, 10 })
	c = with(c, 0, 1, func(in *Instance) { in.Class, in.MemoryGB, in.Lost = Preemptible, 10, 1000 })
	plan, ok := Defrag{Costs: Costs{MoveGBps: 10, Create: 5}}.Plan(c, Request{MemoryGB: 40})
	if !ok || len(plan.Moves) != 1 || plan.Moves[0].Instance != 0 || plan.Moves[0].To == nil ||
		plan.Target != (Placement{0, 3, 0}) || plan.Cost != 60 {
		t.Fatalf("%+v", plan)
	}
}

// The 20 GB job holds a 1g.45gb it could shrink out of, but not into the half it is leaving.
func TestDefragDestinationsAvoidTheJobsInTheWay(t *testing.T) {
	c := cluster(t, "b200", []string{"1g.45gb@0", "1g.45gb@2", "1g.45gb@4", "1g.45gb@6"})
	c = with(c, 0, 2, func(in *Instance) { in.Class, in.MemoryGB = Preemptible, 20 })
	if plan, ok := (Defrag{}).Plan(c, Request{MemoryGB: 20}); ok {
		t.Errorf("moved %s into its own slices to make room for %s", c.name(*plan.Moves[0].To), c.name(plan.Target))
	}
}

// Every plan on random clusters, where some jobs hold more than they asked for, must leave valid
// GPUs with the request in place.
func TestDefragPlansAreValid(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 5))
	names := []string{"a100", "h100", "h200", "b200"}
	plans := 0
	for range 3000 {
		var c Cluster
		for range 1 + r.IntN(3) {
			m, _ := geometry.Lookup(names[r.IntN(len(names))])
			g := GPU{Model: m}
			for range 6 {
				p := r.IntN(len(m.Profiles) - 1)
				st := m.Profiles[p].Starts[r.IntN(len(m.Profiles[p].Starts))]
				if m.Fits(g.State, p, st) {
					g.State = g.State.With(m.Profiles[p], st)
					g.Instances = append(g.Instances, Instance{Profile: p, Start: st, Class: Class(r.IntN(3)),
						MemoryGB: m.Profiles[p].MemoryGB / float64(1+r.IntN(2)), Busy: r.IntN(10) == 0, Lost: float64(r.IntN(100))})
				}
			}
			c = append(c, g)
		}
		req := Request{MemoryGB: float64(1 + r.IntN(180))}
		plan, ok := Defrag{Evict: r.IntN(2) == 0, Costs: Costs{MoveGBps: 4, Create: 3, Restart: 10}}.Plan(c, req)
		if !ok {
			continue
		}
		plans++
		states := make([]geometry.State, len(c))
		for i := range c {
			states[i] = c[i].State
		}
		place := func(p Placement) {
			m := c[p.GPU].Model
			if !m.Fits(states[p.GPU], p.Profile, p.Start) {
				t.Fatalf("plan %+v overlaps", plan)
			}
			states[p.GPU] = states[p.GPU].With(m.Profiles[p.Profile], p.Start)
		}
		// Destinations are created first, while the jobs in the way still run.
		for _, mv := range plan.Moves {
			if mv.To != nil {
				place(*mv.To)
			}
		}
		cost, evicted := 0.0, 0.0
		tm := c[plan.Target.GPU].Model.Profiles[plan.Target.Profile]
		for _, mv := range plan.Moves {
			if mv.To == nil {
				evicted += c[mv.GPU].Instances[mv.Instance].MemoryGB
			}
			in := c[mv.GPU].Instances[mv.Instance]
			m := c[mv.GPU].Model
			if in.Class == Pinned || in.Busy || mv.GPU != plan.Target.GPU || m.Profiles[in.Profile].Mask(in.Start)&tm.Mask(plan.Target.Start) == 0 {
				t.Fatalf("bad move %+v of %+v", mv, in)
			}
			states[mv.GPU] = states[mv.GPU].Without(m.Profiles[in.Profile], in.Start)
			cost += mv.Cost
		}
		place(plan.Target)
		if math.Abs(cost-plan.Cost) > 1e-9 || tm.MemoryGB < req.MemoryGB || evicted >= req.MemoryGB {
			t.Fatalf("cost %v vs %v, target %s for %v GB", cost, plan.Cost, tm.Name, req.MemoryGB)
		}
	}
	if plans < 100 {
		t.Errorf("only %d plans found; the test is not exercising much", plans)
	}
}

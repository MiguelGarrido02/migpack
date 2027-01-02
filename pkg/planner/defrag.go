package planner

import (
	"slices"

	"github.com/MiguelGarrido02/migpack/pkg/geometry"
)

// Costs of moving a job, in seconds. MoveGBps is the checkpoint and restore bandwidth; at 0,
// migratable jobs cannot move.
type Costs struct {
	Create   float64
	MoveGBps float64
	Restart  float64
}

// Defrag makes room for a blocked request by moving jobs into free placements elsewhere (L3).
// With Evict, a job with nowhere to go may be sent back to the queue instead, as long as the
// jobs sent back are smaller in total than the request, so evictions cannot cascade. A plan costing
// more than MaxCost GB·s of disrupted work is dropped; MaxCost 0 means no limit. A job moved
// MaxMoves times is not moved again; MaxMoves 0 means no limit.
type Defrag struct {
	MaxCost  float64
	MaxMoves int
	Evict    bool
	Costs    Costs
}

type Move struct {
	GPU      int
	Instance int        // index in the GPU's Instances
	To       *Placement // nil: evicted back to the queue
	Cost     float64    // GB·s
}

type MovePlan struct {
	Target Placement
	Moves  []Move
	Cost   float64
}

// Plan returns the cheapest set of moves after which r fits, if there is one within MaxCost.
func (d Defrag) Plan(c Cluster, r Request) (MovePlan, bool) {
	states := make([]geometry.State, len(c))
	models := make([]*geometry.Model, len(c))
	for i, g := range c {
		states[i], models[i] = g.State, g.Model
	}
	avoid := reservedMasks(c)
	var best MovePlan
	found := false
	for g, gpu := range c {
		if !r.allowed(g) {
			continue
		}
		m := gpu.Model
		for _, p := range m.Candidates(r.MemoryGB, r.MinSM) {
			pr := m.Profiles[p]
			for _, st := range pr.Starts {
				if gpu.Reserved&pr.Mask(st) != 0 {
					continue
				}
				plan, ok := d.clear(c, states, models, avoid, r, Placement{g, p, st})
				if !ok || len(plan.Moves) == 0 {
					continue
				}
				if !found || plan.Cost < best.Cost || plan.Cost == best.Cost && len(plan.Moves) < len(best.Moves) {
					best, found = plan, true
				}
			}
		}
	}
	if !found || d.MaxCost > 0 && best.Cost > d.MaxCost {
		return MovePlan{}, false
	}
	return best, true
}

// clear moves every instance overlapping the target, largest first, into the best free
// placement left: migratable jobs keep their progress, preemptible ones restart from their last
// checkpoint.
func (d Defrag) clear(c Cluster, states []geometry.State, models []*geometry.Model, avoid []uint8, r Request, t Placement) (MovePlan, bool) {
	g, gpu := t.GPU, c[t.GPU]
	target := gpu.Model.Profiles[t.Profile]
	mask := target.Mask(t.Start)
	var idx []int
	for i, in := range gpu.Instances {
		if gpu.Model.Profiles[in.Profile].Mask(in.Start)&mask == 0 {
			continue
		}
		if in.Busy || in.Class == Pinned || d.MaxMoves > 0 && in.Moves >= d.MaxMoves ||
			in.Class == Migratable && d.Costs.MoveGBps <= 0 {
			return MovePlan{}, false
		}
		idx = append(idx, i)
	}
	slices.SortStableFunc(idx, func(a, b int) int {
		return gpu.Model.Profiles[gpu.Instances[b].Profile].MemSlices - gpu.Model.Profiles[gpu.Instances[a].Profile].MemSlices
	})

	freed := states[g]
	for _, i := range idx {
		in := gpu.Instances[i]
		freed = freed.Without(gpu.Model.Profiles[in.Profile], in.Start)
	}
	if !gpu.Model.Fits(freed, t.Profile, t.Start) {
		return MovePlan{}, false
	}
	// Destinations are created while the jobs in the way still hold their slices, and must leave
	// room for the target once those are gone.
	work := slices.Clone(states)
	work[g] = geometry.State{Mem: states[g].Mem | mask, SM: freed.SM + max(states[g].SM-freed.SM, uint8(target.SMSlices))}

	plan := MovePlan{Target: t}
	evicted := 0.0
	for _, i := range idx {
		in := gpu.Instances[i]
		mv := Move{GPU: g, Instance: i}
		to, ok := Place(work, models, Request{MemoryGB: in.MemoryGB, MinSM: gpu.Model.Profiles[in.Profile].SMSlices}, BestFit, avoid)
		if ok {
			work[to.GPU] = work[to.GPU].With(models[to.GPU].Profiles[to.Profile], to.Start)
			mv.To = &to
		} else if evicted += in.MemoryGB; !d.Evict || evicted >= r.MemoryGB {
			return MovePlan{}, false
		}
		k := d.Costs
		switch {
		case in.Class == Migratable && ok:
			secs := in.MemoryGB / k.MoveGBps
			mv.Cost = (max(secs, k.Create) + secs) * in.MemoryGB
		case in.Class == Migratable:
			mv.Cost = 2 * in.MemoryGB / k.MoveGBps * in.MemoryGB
		case ok:
			mv.Cost = (in.Lost + k.Create + k.Restart) * in.MemoryGB
		default:
			mv.Cost = (in.Lost + k.Restart) * in.MemoryGB
		}
		plan.Moves = append(plan.Moves, mv)
		plan.Cost += mv.Cost
	}
	return plan, true
}

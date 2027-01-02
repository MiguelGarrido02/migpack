package planner

import (
	"fmt"
	"math/bits"
	"slices"

	"github.com/MiguelGarrido02/migpack/pkg/geometry"
)

type Class uint8

const (
	Pinned Class = iota
	Preemptible
	Migratable
)

var classNames = []string{"pinned", "preemptible", "migratable"}

func (c Class) String() string { return classNames[c] }

func ParseClass(s string) (Class, error) {
	if s == "" {
		return Pinned, nil
	}
	i := slices.Index(classNames, s)
	if i < 0 {
		return 0, fmt.Errorf("unknown job class %q (want %v)", s, classNames)
	}
	return Class(i), nil
}

type Request struct {
	ID       string
	MemoryGB float64
	MinSM    int
	Class    Class
	Waiting  float64 // seconds since it was queued
	Only     []bool  // if not nil, the GPUs the request may use
}

func (r Request) allowed(g int) bool { return r.Only == nil || g < len(r.Only) && r.Only[g] }

type Instance struct {
	Profile  int
	Start    int
	Job      string
	Class    Class
	MemoryGB float64 // what the job asked for
	Busy     bool    // being created, destroyed or moved; never moved by L3
	Moves    int
	Lost     float64 // seconds of work an eviction would throw away
}

type GPU struct {
	Model     *geometry.Model
	State     geometry.State
	Instances []Instance
	Reserved  uint8 // memory slices promised to a request that L3 is making room for
}

type Cluster []GPU

type Placement struct{ GPU, Profile, Start int }

type Policy uint8

const (
	FirstFit Policy = iota
	BestFit
	MinFrag
	MaxReach
)

var policyNames = []string{"firstfit", "bestfit", "minfrag", "maxreach"}

func (p Policy) String() string { return policyNames[p] }

func ParsePolicy(s string) (Policy, error) {
	if s == "" {
		return FirstFit, nil
	}
	i := slices.Index(policyNames, s)
	if i < 0 {
		return 0, fmt.Errorf("unknown placement policy %q (want %v)", s, policyNames)
	}
	return Policy(i), nil
}

// Place picks where a request goes now (L1). avoid, if not nil, holds per-GPU memory slices
// that must stay free.
func Place(states []geometry.State, models []*geometry.Model, r Request, pol Policy, avoid []uint8) (Placement, bool) {
	var best Placement
	var bestScore [2]float64
	found := false
	var last *geometry.Model
	var cands []int
	for g, s := range states {
		if !r.allowed(g) {
			continue
		}
		m := models[g]
		if m != last {
			last, cands = m, m.Candidates(r.MemoryGB, r.MinSM)
		}
		for _, p := range cands {
			pr := m.Profiles[p]
			for _, st := range pr.Starts {
				if !m.Fits(s, p, st) || (avoid != nil && avoid[g]&pr.Mask(st) != 0) {
					continue
				}
				if pol == FirstFit {
					return Placement{g, p, st}, true
				}
				score := scoreOf(pol, m, s, s.With(pr, st), pr.MemoryGB-r.MemoryGB)
				if !found || score[0] < bestScore[0] || (score[0] == bestScore[0] && score[1] < bestScore[1]) {
					best, bestScore, found = Placement{g, p, st}, score, true
				}
			}
		}
	}
	return best, found
}

// Lower is better. Best-fit prefers the least memory wasted to rounding, which only varies
// across GPU models, then the tightest GPU.
func scoreOf(pol Policy, m *geometry.Model, before, after geometry.State, waste float64) [2]float64 {
	tight := float64(after.FreeMem()*8 + after.FreeSM())
	switch pol {
	case MinFrag:
		return [2]float64{m.FragCost(after) - m.FragCost(before), tight}
	case MaxReach:
		return [2]float64{-float64(m.Reach(after)) / float64(m.Reach(before)), tight}
	default:
		return [2]float64{waste, tight}
	}
}

type Order uint8

const (
	FIFO Order = iota
	LargestFirst
)

func ParseOrder(s string) (Order, error) {
	switch s {
	case "", "fifo":
		return FIFO, nil
	case "largest":
		return LargestFirst, nil
	}
	return 0, fmt.Errorf("unknown queue order %q (want fifo or largest)", s)
}

// Replan decides what to start from the queue (L2), which the caller gives oldest first. With
// ReserveAfter > 0, the first request that has waited that long and still cannot be placed gets
// the region closest to free reserved, so that smaller requests cannot keep taking it.
type Replan struct {
	Policy       Policy
	Order        Order
	ReserveAfter float64
}

type Assignment struct {
	Request int
	Placement
}

func (cfg Replan) Plan(c Cluster, queue []Request) []Assignment {
	c = slices.Clone(c) // kept current, so that a reservation sees what this plan started
	states := make([]geometry.State, len(c))
	models := make([]*geometry.Model, len(c))
	for i, g := range c {
		states[i], models[i] = g.State, g.Model
	}
	order := make([]int, len(queue))
	for i := range order {
		order[i] = i
	}
	if cfg.Order == LargestFirst {
		slices.SortStableFunc(order, func(a, b int) int {
			switch {
			case queue[a].MemoryGB > queue[b].MemoryGB:
				return -1
			case queue[a].MemoryGB < queue[b].MemoryGB:
				return 1
			}
			return 0
		})
	}

	type key struct {
		gb float64
		sm int
	}
	failed := map[key]int{} // request shape -> epoch in which it last failed
	epoch := 0
	avoid := reservedMasks(c)
	reserved := false
	var out []Assignment
	for _, i := range order {
		r := queue[i]
		k := key{r.MemoryGB, r.MinSM}
		if e, ok := failed[k]; ok && e == epoch && r.Only == nil {
			continue
		}
		if p, ok := Place(states, models, r, cfg.Policy, avoid); ok {
			states[p.GPU] = states[p.GPU].With(models[p.GPU].Profiles[p.Profile], p.Start)
			g := &c[p.GPU]
			g.State = states[p.GPU]
			g.Instances = append(slices.Clip(g.Instances), Instance{Profile: p.Profile, Start: p.Start, Job: r.ID, Class: r.Class, MemoryGB: r.MemoryGB, Busy: true})
			out = append(out, Assignment{i, p})
			epoch++
			continue
		}
		if r.Only == nil {
			failed[k] = epoch
		}
		if !reserved && cfg.ReserveAfter > 0 && r.Waiting >= cfg.ReserveAfter {
			if g, mask, ok := reserve(c, r); ok {
				if avoid == nil {
					avoid = make([]uint8, len(c))
				}
				avoid[g] |= mask
				reserved = true
				epoch++
			}
		}
	}
	return out
}

func reservedMasks(c Cluster) []uint8 {
	var out []uint8
	for i, g := range c {
		if g.Reserved != 0 {
			if out == nil {
				out = make([]uint8, len(c))
			}
			out[i] = g.Reserved
		}
	}
	return out
}

// reserve finds the region a blocked request would need to clear the fewest memory slices for.
func reserve(c Cluster, r Request) (int, uint8, bool) {
	bestG, bestMask, bestUsed := 0, uint8(0), -1
	for g, gpu := range c {
		if !r.allowed(g) {
			continue
		}
		m := gpu.Model
		for _, p := range m.Candidates(r.MemoryGB, r.MinSM) {
			pr := m.Profiles[p]
			for _, st := range pr.Starts {
				mask := pr.Mask(st)
				freedSM := 0
				for _, in := range gpu.Instances {
					if m.Profiles[in.Profile].Mask(in.Start)&mask != 0 {
						freedSM += m.Profiles[in.Profile].SMSlices
					}
				}
				if gpu.State.FreeSM()+freedSM < pr.SMSlices || gpu.Reserved&mask != 0 {
					continue
				}
				used := bits.OnesCount8(gpu.State.Mem & mask)
				if bestUsed < 0 || used < bestUsed {
					bestG, bestMask, bestUsed = g, mask, used
				}
			}
		}
	}
	return bestG, bestMask, bestUsed >= 0
}

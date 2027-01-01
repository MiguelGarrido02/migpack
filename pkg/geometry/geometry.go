package geometry

import (
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"
)

// Every MIG-capable datacenter GPU from Ampere to Blackwell has 8 memory and 7 compute slices.
const (
	MemSlices = 8
	SMSlices  = 7
)

type Profile struct {
	Name      string
	MemoryGB  float64 // nominal, as printed in the name
	MemSlices int
	SMSlices  int
	Starts    []int // memory-slice offsets the profile may start at
	Verified  bool  // Starts taken from NVIDIA's documentation rather than inferred
}

// Mask is the set of memory slices the profile occupies when it starts at start.
func (p Profile) Mask(start int) uint8 { return uint8((1<<p.MemSlices - 1) << start) }

// State is what one GPU has allocated: used memory slices as a bit set, and used SMs.
type State struct {
	Mem uint8
	SM  uint8
}

func (s State) With(p Profile, start int) State {
	return State{Mem: s.Mem | p.Mask(start), SM: s.SM + uint8(p.SMSlices)}
}

func (s State) Without(p Profile, start int) State {
	return State{Mem: s.Mem &^ p.Mask(start), SM: s.SM - uint8(p.SMSlices)}
}

func (s State) FreeMem() int { return MemSlices - bits.OnesCount8(s.Mem) }
func (s State) FreeSM() int  { return SMSlices - int(s.SM) }

func (s State) index() int { return int(s.Mem)<<3 | int(s.SM) }

type Model struct {
	Name     string
	Profiles []Profile // ordered by memory, then compute
	frag     [1 << 11]float64
	reach    [1 << 11]int
}

// CapacityGB is the memory of the whole GPU.
func (m *Model) CapacityGB() float64 { return m.Profiles[len(m.Profiles)-1].MemoryGB }

func (m *Model) Profile(name string) (int, bool) {
	i := slices.IndexFunc(m.Profiles, func(p Profile) bool { return p.Name == name })
	return i, i >= 0
}

func (m *Model) Fits(s State, p, start int) bool {
	pr := m.Profiles[p]
	return s.Mem&pr.Mask(start) == 0 && s.FreeSM() >= pr.SMSlices
}

// Candidates returns the profiles that can serve a request: those with at least minSM compute
// slices and the least memory that still holds memGB, fewest compute slices first.
func (m *Model) Candidates(memGB float64, minSM int) []int {
	best := -1.0
	for _, p := range m.Profiles {
		if p.SMSlices >= minSM && p.MemoryGB >= memGB && (best < 0 || p.MemoryGB < best) {
			best = p.MemoryGB
		}
	}
	var out []int
	for i, p := range m.Profiles {
		if p.SMSlices >= minSM && p.MemoryGB == best {
			out = append(out, i)
		}
	}
	return out
}

// FragCost is 1 − mean over profiles of feasible/ideal instances, as defined in arXiv:2512.16099:
// 0 when every profile fits as often as the free capacity allows, towards 1 as placement rules
// strand it.
func (m *Model) FragCost(s State) float64 { return m.frag[s.index()] }

// Lost is, per profile, how many more instances would fit if the free slices were contiguous.
func (m *Model) Lost(s State) []int {
	out := make([]int, len(m.Profiles))
	for i := range m.Profiles {
		ideal, feasible := m.fit(s, i)
		out[i] = ideal - feasible
	}
	return out
}

// Reach counts the maximal configurations still reachable from s by adding instances (MIGM,
// arXiv:2508.18556).
func (m *Model) Reach(s State) int { return m.reach[s.index()] }

func (m *Model) fit(s State, p int) (ideal, feasible int) {
	pr := m.Profiles[p]
	bySM := s.FreeSM() / pr.SMSlices
	ideal = min(s.FreeMem()/pr.MemSlices, bySM)
	for _, st := range pr.Starts {
		if s.Mem&pr.Mask(st) == 0 {
			feasible++
		}
	}
	return ideal, min(feasible, bySM)
}

func (m *Model) precompute() {
	type cand struct{ p, start int }
	var cands []cand
	for p, pr := range m.Profiles {
		for _, st := range pr.Starts {
			cands = append(cands, cand{p, st})
		}
	}
	maximal := func(s State) bool {
		for _, c := range cands {
			if m.Fits(s, c.p, c.start) {
				return false
			}
		}
		return true
	}
	memo := make(map[[2]int]int)
	var count func(i int, s State) int
	count = func(i int, s State) int {
		if i == len(cands) {
			if maximal(s) {
				return 1
			}
			return 0
		}
		key := [2]int{i, s.index()}
		if v, ok := memo[key]; ok {
			return v
		}
		n := count(i+1, s)
		if c := cands[i]; m.Fits(s, c.p, c.start) {
			n += count(i+1, s.With(m.Profiles[c.p], c.start))
		}
		memo[key] = n
		return n
	}
	for mem := 0; mem < 1<<MemSlices; mem++ {
		for sm := 0; sm <= SMSlices; sm++ {
			s := State{Mem: uint8(mem), SM: uint8(sm)}
			sum := 0.0
			for p := range m.Profiles {
				ideal, feasible := m.fit(s, p)
				if ideal == 0 {
					sum++
				} else {
					sum += float64(feasible) / float64(ideal)
				}
			}
			m.frag[s.index()] = 1 - sum/float64(len(m.Profiles))
			m.reach[s.index()] = count(0, s)
		}
	}
}

var models = map[string]*Model{}

// Lookup returns the model gpu-sim and fake-gpu-operator call name: a100, h100, h200 or b200.
func Lookup(name string) (*Model, error) {
	m, ok := models[strings.ToLower(name)]
	if !ok {
		return nil, fmt.Errorf("unknown GPU model %q (known: %s)", name, strings.Join(Names(), ", "))
	}
	return m, nil
}

func Names() []string {
	out := make([]string, 0, len(models))
	for n := range models {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// shape is shared by every model. Starts follow A100's `nvidia-smi mig -lgipp`; NVIDIA prints no
// placement table for later models, and for A100's 2-slice 1g profile.
var shape = []struct {
	mem, sm  int
	starts   []int
	verified bool
}{
	{1, 1, []int{0, 1, 2, 3, 4, 5, 6}, true},
	{2, 1, []int{0, 2, 4, 6}, false},
	{2, 2, []int{0, 2, 4}, true},
	{4, 3, []int{0, 4}, true},
	{4, 4, []int{0}, true},
	{8, 7, []int{0}, true},
}

func register(name string, documented bool, profiles ...string) {
	m := &Model{Name: name}
	for i, pn := range profiles {
		gb, err := strconv.ParseFloat(strings.TrimSuffix(pn[strings.IndexByte(pn, '.')+1:], "gb"), 64)
		if err != nil {
			panic(err)
		}
		sh := shape[i]
		m.Profiles = append(m.Profiles, Profile{
			Name: pn, MemoryGB: gb, MemSlices: sh.mem, SMSlices: sh.sm,
			Starts: sh.starts, Verified: documented && sh.verified,
		})
	}
	m.precompute()
	models[name] = m
}

func init() {
	register("a100", true, "1g.5gb", "1g.10gb", "2g.10gb", "3g.20gb", "4g.20gb", "7g.40gb")
	register("h100", false, "1g.10gb", "1g.20gb", "2g.20gb", "3g.40gb", "4g.40gb", "7g.80gb")
	register("h200", false, "1g.18gb", "1g.35gb", "2g.35gb", "3g.71gb", "4g.71gb", "7g.141gb")
	register("b200", false, "1g.23gb", "1g.45gb", "2g.45gb", "3g.90gb", "4g.90gb", "7g.180gb")
}

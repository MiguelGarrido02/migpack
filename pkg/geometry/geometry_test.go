package geometry

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

func mustModel(t *testing.T, name string) *Model {
	t.Helper()
	m, err := Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// NVIDIA's "max instances" column is the same for every model.
func TestMaxInstancesMatchesNVIDIA(t *testing.T) {
	want := []int{7, 4, 3, 2, 1, 1}
	for _, name := range Names() {
		m := mustModel(t, name)
		for i := range m.Profiles {
			s, n := State{}, 0
			for _, st := range m.Profiles[i].Starts {
				if m.Fits(s, i, st) {
					s, n = s.With(m.Profiles[i], st), n+1
				}
			}
			if n != want[i] {
				t.Errorf("%s %s: %d instances, NVIDIA says %d", name, m.Profiles[i].Name, n, want[i])
			}
		}
	}
}

func TestStartsStayOnTheGPUAndNeverOverlapThemselves(t *testing.T) {
	for _, name := range Names() {
		m := mustModel(t, name)
		for _, p := range m.Profiles {
			var seen uint8
			for _, st := range p.Starts {
				if st+p.MemSlices > MemSlices {
					t.Errorf("%s %s@%d runs off the GPU", name, p.Name, st)
				}
				if seen&p.Mask(st) != 0 {
					t.Errorf("%s %s@%d overlaps another start", name, p.Name, st)
				}
				seen |= p.Mask(st)
			}
		}
	}
}

type inst struct {
	profile string
	start   int
}

func place(t *testing.T, m *Model, layout []inst) (State, bool) {
	t.Helper()
	var s State
	for _, in := range layout {
		p, ok := m.Profile(in.profile)
		if !ok {
			t.Fatalf("no profile %s", in.profile)
		}
		if !slices.Contains(m.Profiles[p].Starts, in.start) || !m.Fits(s, p, in.start) {
			return s, false
		}
		s = s.With(m.Profiles[p], in.start)
	}
	return s, true
}

func TestA100Layouts(t *testing.T) {
	m := mustModel(t, "a100")
	valid := [][]inst{
		{{"7g.40gb", 0}},
		{{"4g.20gb", 0}, {"3g.20gb", 4}},
		{{"4g.20gb", 0}, {"2g.10gb", 4}, {"1g.5gb", 6}},
		{{"3g.20gb", 0}, {"3g.20gb", 4}},
		{{"2g.10gb", 0}, {"2g.10gb", 2}, {"2g.10gb", 4}, {"1g.5gb", 6}},
		{{"3g.20gb", 4}, {"2g.10gb", 0}, {"1g.5gb", 2}, {"1g.5gb", 3}},
		{{"1g.5gb", 0}, {"1g.5gb", 1}, {"1g.5gb", 2}, {"1g.5gb", 3}, {"1g.5gb", 4}, {"1g.5gb", 5}, {"1g.5gb", 6}},
	}
	for _, l := range valid {
		if _, ok := place(t, m, l); !ok {
			t.Errorf("valid layout rejected: %v", l)
		}
	}
	invalid := [][]inst{
		{{"4g.20gb", 4}},
		{{"2g.10gb", 6}},
		{{"1g.5gb", 7}},
		{{"3g.20gb", 0}, {"4g.20gb", 0}},
		{{"4g.20gb", 0}, {"3g.20gb", 4}, {"1g.5gb", 0}},
		{{"3g.20gb", 0}, {"3g.20gb", 4}, {"1g.5gb", 3}},
	}
	for _, l := range invalid {
		if _, ok := place(t, m, l); ok {
			t.Errorf("invalid layout accepted: %v", l)
		}
	}
}

func TestCandidates(t *testing.T) {
	m := mustModel(t, "h100")
	names := func(idx []int) []string {
		var out []string
		for _, i := range idx {
			out = append(out, m.Profiles[i].Name)
		}
		return out
	}
	cases := []struct {
		gb    float64
		minSM int
		want  []string
	}{
		{0.5, 0, []string{"1g.10gb"}},
		{10, 0, []string{"1g.10gb"}},
		{10.01, 0, []string{"1g.20gb", "2g.20gb"}},
		{15, 2, []string{"2g.20gb"}},
		{30, 0, []string{"3g.40gb", "4g.40gb"}},
		{30, 4, []string{"4g.40gb"}},
		{10, 5, []string{"7g.80gb"}},
		{80, 0, []string{"7g.80gb"}},
		{80.5, 0, nil},
		{10, 8, nil},
	}
	for _, c := range cases {
		if got := names(m.Candidates(c.gb, c.minSM)); !slices.Equal(got, c.want) {
			t.Errorf("Candidates(%v, %d) = %v, want %v", c.gb, c.minSM, got, c.want)
		}
	}
}

func TestFragCost(t *testing.T) {
	m := mustModel(t, "h100")
	if got := m.FragCost(State{}); got != 0 {
		t.Errorf("empty GPU: %v", got)
	}
	full, _ := place(t, m, []inst{{"7g.80gb", 0}})
	if got := m.FragCost(full); got != 0 {
		t.Errorf("full GPU: %v", got)
	}
	// Two 1g instances at 0 and 4 leave room for a 3g and a 4g by capacity, but no start is free.
	s, _ := place(t, m, []inst{{"1g.10gb", 0}, {"1g.10gb", 4}})
	want := 1 - (1+2.0/3+0.5+0+0+1)/6
	if got := m.FragCost(s); math.Abs(got-want) > 1e-12 {
		t.Errorf("FragCost = %v, want %v", got, want)
	}
	if got := m.Lost(s); !slices.Equal(got, []int{0, 1, 1, 1, 1, 0}) {
		t.Errorf("Lost = %v", got)
	}
}

// Adding an instance can only remove futures, never add them, and every state has one.
func TestReachIsMonotone(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, name := range Names() {
		m := mustModel(t, name)
		if got := m.Reach(mustState(t, m, []inst{{m.Profiles[5].Name, 0}})); got != 1 {
			t.Errorf("%s: full GPU reaches %d configurations, want 1", name, got)
		}
		for range 2000 {
			var s State
			for range 4 {
				p := r.IntN(len(m.Profiles))
				st := m.Profiles[p].Starts[r.IntN(len(m.Profiles[p].Starts))]
				if !m.Fits(s, p, st) {
					continue
				}
				next := s.With(m.Profiles[p], st)
				if m.Reach(next) > m.Reach(s) || m.Reach(next) < 1 {
					t.Fatalf("%s: Reach %d -> %d", name, m.Reach(s), m.Reach(next))
				}
				s = next
			}
		}
	}
}

func mustState(t *testing.T, m *Model, l []inst) State {
	s, ok := place(t, m, l)
	if !ok {
		t.Fatalf("layout %v does not fit", l)
	}
	return s
}

func TestWithoutUndoesWith(t *testing.T) {
	m := mustModel(t, "b200")
	s := mustState(t, m, []inst{{"3g.90gb", 4}, {"1g.23gb", 0}})
	p, _ := m.Profile("3g.90gb")
	if got, want := s.Without(m.Profiles[p], 4), mustState(t, m, []inst{{"1g.23gb", 0}}); got != want {
		t.Errorf("%+v != %+v", got, want)
	}
}

func TestLookup(t *testing.T) {
	if _, err := Lookup("H100"); err != nil {
		t.Error(err)
	}
	if _, err := Lookup("t4"); err == nil {
		t.Error("t4 has no MIG")
	}
	if got := mustModel(t, "b200").CapacityGB(); got != 180 {
		t.Errorf("b200 capacity %v", got)
	}
}

// NVIDIA's MIG user guide draws 19 valid A100-40GB layouts of 1g.5gb, 2g.10gb, 3g.20gb, 4g.20gb
// and 7g.40gb, each one full; the model must allow exactly those.
func TestA100HasNVIDIAsNineteenLayouts(t *testing.T) {
	m := mustModel(t, "a100")
	var cands []inst
	for _, name := range []string{"1g.5gb", "2g.10gb", "3g.20gb", "4g.20gb", "7g.40gb"} {
		p, _ := m.Profile(name)
		for _, st := range m.Profiles[p].Starts {
			cands = append(cands, inst{name, st})
		}
	}
	n := 0
	var walk func(i int, s State)
	walk = func(i int, s State) {
		if i == len(cands) {
			for _, c := range cands {
				if p, _ := m.Profile(c.profile); m.Fits(s, p, c.start) {
					return
				}
			}
			n++
			return
		}
		walk(i+1, s)
		if p, _ := m.Profile(cands[i].profile); m.Fits(s, p, cands[i].start) {
			walk(i+1, s.With(m.Profiles[p], cands[i].start))
		}
	}
	walk(0, State{})
	if n != 19 {
		t.Errorf("%d maximal layouts, NVIDIA documents 19", n)
	}
}

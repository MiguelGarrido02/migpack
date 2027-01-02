package planner

import (
	"slices"
	"testing"

	"github.com/MiguelGarrido02/migpack/pkg/geometry"
)

func model(t *testing.T, name string) *geometry.Model {
	t.Helper()
	m, err := geometry.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// cluster builds GPUs from "profile@start" lists.
func cluster(t *testing.T, name string, gpus ...[]string) Cluster {
	t.Helper()
	m := model(t, name)
	var c Cluster
	for _, layout := range gpus {
		g := GPU{Model: m}
		for _, s := range layout {
			var prof string
			var start int
			for i := len(s) - 1; i >= 0; i-- {
				if s[i] == '@' {
					prof, start = s[:i], int(s[i+1]-'0')
					break
				}
			}
			p, ok := m.Profile(prof)
			if !ok || !m.Fits(g.State, p, start) {
				t.Fatalf("cannot place %s", s)
			}
			g.State = g.State.With(m.Profiles[p], start)
			g.Instances = append(g.Instances, Instance{Profile: p, Start: start, Job: s})
		}
		c = append(c, g)
	}
	return c
}

func place(c Cluster, r Request, pol Policy, avoid []uint8) (Placement, bool) {
	states := make([]geometry.State, len(c))
	models := make([]*geometry.Model, len(c))
	for i, g := range c {
		states[i], models[i] = g.State, g.Model
	}
	return Place(states, models, r, pol, avoid)
}

func (c Cluster) name(p Placement) string {
	m := c[p.GPU].Model
	return m.Profiles[p.Profile].Name + "@" + string(rune('0'+p.Start))
}

func TestPlacePolicies(t *testing.T) {
	// GPU 0 is empty, GPU 1 has a 3g at 0, so a 3g request fits the second half of either.
	c := cluster(t, "h100", nil, []string{"3g.40gb@0"})
	r := Request{MemoryGB: 35}
	want := map[Policy]Placement{
		FirstFit: {0, 3, 0},
		BestFit:  {1, 3, 4},
		MinFrag:  {1, 3, 4},
		MaxReach: {1, 3, 4},
	}
	for pol, w := range want {
		if got, ok := place(c, r, pol, nil); !ok || got != w {
			t.Errorf("%v: got %v %v, want %v", pol, got, ok, w)
		}
	}
}

// A 1g request on an empty GPU should not split it in the middle when fragmentation matters.
func TestMinFragKeepsHalvesWhole(t *testing.T) {
	c := cluster(t, "h100", nil)
	for _, pol := range []Policy{MinFrag, MaxReach} {
		p, ok := place(c, Request{MemoryGB: 5}, pol, nil)
		if !ok {
			t.Fatal("no placement")
		}
		if p.Start != 0 && p.Start != 6 {
			t.Errorf("%v put a 1g at %d", pol, p.Start)
		}
	}
}

func TestBestFitPrefersLeastWasteAcrossModels(t *testing.T) {
	h100, h200 := model(t, "h100"), model(t, "h200")
	states := make([]geometry.State, 2)
	p, ok := Place(states, []*geometry.Model{h100, h200}, Request{MemoryGB: 17}, BestFit, nil)
	if !ok || p.GPU != 1 || h200.Profiles[p.Profile].Name != "1g.18gb" {
		t.Errorf("got %+v", p)
	}
	if p, _ := Place(states, []*geometry.Model{h100, h200}, Request{MemoryGB: 17}, FirstFit, nil); p.GPU != 0 {
		t.Errorf("first-fit went to GPU %d", p.GPU)
	}
}

func TestPlaceRespectsAvoidAndMinSM(t *testing.T) {
	c := cluster(t, "h100", nil)
	if _, ok := place(c, Request{MemoryGB: 40}, FirstFit, []uint8{0b00010001}); ok {
		t.Error("placed over a reserved slice")
	}
	p, ok := place(c, Request{MemoryGB: 40}, FirstFit, []uint8{0b00010000})
	if !ok || c.name(p) != "4g.40gb@0" && c.name(p) != "3g.40gb@0" {
		t.Errorf("got %v", p)
	}
	if p, _ := place(c, Request{MemoryGB: 10, MinSM: 4}, FirstFit, nil); c.name(p) != "4g.40gb@0" {
		t.Errorf("minSM 4 got %s", c.name(p))
	}
	if _, ok := place(c, Request{MemoryGB: 100}, FirstFit, nil); ok {
		t.Error("placed 100 GB on an H100")
	}
}

func TestReplanSkipsBlockedShapesButKeepsGoing(t *testing.T) {
	c := cluster(t, "h100", []string{"3g.40gb@0"})
	queue := []Request{{ID: "big", MemoryGB: 80}, {ID: "big2", MemoryGB: 80}, {ID: "half", MemoryGB: 40}, {ID: "small", MemoryGB: 5}}
	got := Replan{}.Plan(c, queue)
	var ids []string
	for _, a := range got {
		ids = append(ids, queue[a.Request].ID)
	}
	if !slices.Equal(ids, []string{"half"}) {
		t.Errorf("started %v", ids)
	}
}

func TestReplanLargestFirst(t *testing.T) {
	c := cluster(t, "h100", nil)
	queue := []Request{{ID: "a", MemoryGB: 5}, {ID: "b", MemoryGB: 80}}
	if got := (Replan{Order: LargestFirst}).Plan(c, queue); len(got) != 1 || queue[got[0].Request].ID != "b" {
		t.Errorf("got %v", got)
	}
	if got := (Replan{}).Plan(c, queue); len(got) != 1 || queue[got[0].Request].ID != "a" {
		t.Errorf("fifo got %v", got)
	}
}

// Once the oldest request has waited long enough, smaller ones may no longer take its region.
func TestReplanReservesForStarvingRequest(t *testing.T) {
	c := cluster(t, "h100", []string{"1g.10gb@0"}, []string{"3g.40gb@0", "1g.10gb@4"})
	queue := []Request{{ID: "big", MemoryGB: 80, Waiting: 100}, {ID: "small", MemoryGB: 5}}
	if got := (Replan{}).Plan(c, queue); len(got) != 1 {
		t.Fatalf("without reservation: %v", got)
	}
	got := (Replan{ReserveAfter: 50}).Plan(c, queue)
	for _, a := range got {
		if a.GPU == 0 {
			t.Errorf("small request took the reserved GPU: %+v", a)
		}
	}
	if len(got) != 1 {
		t.Errorf("small request should still start on GPU 1: %v", got)
	}
	if got := (Replan{ReserveAfter: 500}).Plan(c, queue); len(got) != 1 || got[0].GPU != 0 {
		t.Errorf("reservation before its time: %v", got)
	}
}

// The reservation must see what this plan has already started: once the older 40 GB request
// fills half of GPU 0, GPU 1 is the one closest to free for the whole-GPU request.
func TestReplanReservesAfterWhatItStarted(t *testing.T) {
	c := cluster(t, "h100", []string{"1g.10gb@0"}, []string{"1g.10gb@0", "1g.10gb@1"})
	queue := []Request{{ID: "half", MemoryGB: 40, Waiting: 200}, {ID: "big", MemoryGB: 80, Waiting: 100}, {ID: "small", MemoryGB: 5}}
	got := (Replan{ReserveAfter: 50}).Plan(c, queue)
	if len(got) != 2 || queue[got[0].Request].ID != "half" || got[0].GPU != 0 || got[1].GPU != 0 {
		t.Errorf("want half and small on GPU 0, got %+v", got)
	}
	if len(c[0].Instances) != 1 {
		t.Error("Plan changed the caller's cluster")
	}
}

func TestParse(t *testing.T) {
	for _, s := range []string{"firstfit", "bestfit", "minfrag", "maxreach"} {
		if p, err := ParsePolicy(s); err != nil || p.String() != s {
			t.Errorf("%s: %v %v", s, p, err)
		}
	}
	for _, s := range []string{"pinned", "preemptible", "migratable"} {
		if c, err := ParseClass(s); err != nil || c.String() != s {
			t.Errorf("%s: %v %v", s, c, err)
		}
	}
	if _, err := ParsePolicy("worstfit"); err == nil {
		t.Error("accepted worstfit")
	}
	if _, err := ParseOrder("lifo"); err == nil {
		t.Error("accepted lifo")
	}
}

func TestRequestsStayOnTheGPUsTheyMayUse(t *testing.T) {
	c := cluster(t, "h100", nil, nil, []string{"4g.40gb@0"})
	only := []bool{false, false, true}
	if p, ok := place(c, Request{MemoryGB: 40, Only: only}, BestFit, nil); !ok || p.GPU != 2 {
		t.Errorf("%+v %v", p, ok)
	}
	queue := []Request{{ID: "a", MemoryGB: 80, Only: only}, {ID: "b", MemoryGB: 80}, {ID: "c", MemoryGB: 10, Only: only}}
	if got := (Replan{Policy: BestFit}).Plan(c, queue); len(got) != 2 || got[0].Request != 1 || got[1].Request != 2 || got[1].GPU != 2 {
		t.Errorf("%+v", got)
	}
	// a's reservation must land on the one GPU it may use, which then keeps c out.
	queue[0].Waiting = 10
	if got := (Replan{Policy: BestFit, ReserveAfter: 1}).Plan(c, queue); len(got) != 1 || got[0].Request != 1 {
		t.Errorf("%+v", got)
	}
}

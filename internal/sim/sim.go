package sim

import (
	"container/heap"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"

	"github.com/MiguelGarrido02/migpack/internal/metrics"
	"github.com/MiguelGarrido02/migpack/internal/trace"
	"github.com/MiguelGarrido02/migpack/pkg/geometry"
	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

type Pool struct {
	Model string `json:"model"`
	Count int    `json:"count"`
}

type Workload struct {
	Synthetic   *trace.Synthetic `json:"synthetic,omitempty"`
	File        string           `json:"file,omitempty"`
	TimeScale   float64          `json:"timeScale,omitempty"`   // multiplies a file's arrival times
	MaxDuration float64          `json:"maxDuration,omitempty"` // drops a file's longer jobs
	Limit       int              `json:"limit,omitempty"`
}

// Costs are in seconds, except MoveGBps.
type Costs struct {
	Create   float64 `json:"create"`
	Destroy  float64 `json:"destroy"`
	MoveGBps float64 `json:"moveGBps"`
	Restart  float64 `json:"restart"`
}

type Config struct {
	Cluster      []Pool   `json:"cluster"`
	Workload     Workload `json:"workload"`
	Placement    string   `json:"placement"`
	Order        string   `json:"order"`
	ReserveAfter float64  `json:"reserveAfter"`
	Costs        Costs    `json:"costs"`
	Seed         uint64   `json:"seed"`
}

type Result struct {
	Jobs       int                        `json:"jobs"`
	Completed  int                        `json:"completed"`
	Rejected   int                        `json:"rejected"`
	UsefulUtil float64                    `json:"usefulUtil"` // requested GB·s of running jobs / capacity GB·s
	AllocUtil  float64                    `json:"allocUtil"`  // GB·s of existing instances / capacity GB·s
	Frag       float64                    `json:"frag"`       // time-weighted mean FragCost
	Wait       metrics.Summary            `json:"wait"`
	WaitBySize map[string]metrics.Summary `json:"waitBySize"`
	JCT        metrics.Summary            `json:"jct"`
	Makespan   float64                    `json:"makespan"`
	Events     int                        `json:"events"`
}

type cluster struct {
	models   []*geometry.Model
	capacity float64
	replan   planner.Replan
}

func (c Config) build() (cluster, error) {
	var cl cluster
	if len(c.Cluster) == 0 {
		return cl, errors.New("cluster is empty")
	}
	for _, p := range c.Cluster {
		m, err := geometry.Lookup(p.Model)
		if err != nil {
			return cl, err
		}
		if p.Count <= 0 {
			return cl, fmt.Errorf("pool %s: count must be positive", p.Model)
		}
		for range p.Count {
			cl.models = append(cl.models, m)
			cl.capacity += m.CapacityGB()
		}
	}
	var err error
	if cl.replan.Policy, err = planner.ParsePolicy(c.Placement); err != nil {
		return cl, err
	}
	if cl.replan.Order, err = planner.ParseOrder(c.Order); err != nil {
		return cl, err
	}
	cl.replan.ReserveAfter = c.ReserveAfter
	k := c.Costs
	for _, v := range []float64{k.Create, k.Destroy, k.MoveGBps, k.Restart, c.ReserveAfter} {
		if v < 0 || !finite(v) {
			return cl, errors.New("costs and thresholds must be finite and non-negative")
		}
	}
	return cl, nil
}

// Jobs produces the workload: generated from Synthetic, or read from File, relative to dir
// unless absolute.
func (c Config) Jobs(dir string) ([]trace.Job, error) {
	cl, err := c.build()
	if err != nil {
		return nil, err
	}
	w := c.Workload
	switch {
	case (w.Synthetic == nil) == (w.File == ""):
		return nil, errors.New("workload needs exactly one of synthetic and file")
	case w.Synthetic != nil:
		return w.Synthetic.Generate(rand.New(rand.NewPCG(c.Seed, c.Seed^0x9e3779b97f4a7c15)), cl.capacity)
	}
	path := w.File
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	jobs, err := trace.ReadCSV(f)
	if err != nil {
		return nil, err
	}
	if w.TimeScale < 0 || w.MaxDuration < 0 || w.Limit < 0 {
		return nil, errors.New("timeScale, maxDuration and limit must not be negative")
	}
	if w.MaxDuration > 0 {
		jobs = slices.DeleteFunc(jobs, func(j trace.Job) bool { return j.Duration > w.MaxDuration })
	}
	if w.Limit > 0 && len(jobs) > w.Limit {
		jobs = jobs[:w.Limit]
	}
	scale := w.TimeScale
	if scale == 0 {
		scale = 1
	}
	for i := len(jobs) - 1; i >= 0; i-- {
		jobs[i].Arrival = (jobs[i].Arrival - jobs[0].Arrival) * scale
	}
	return jobs, nil
}

type phase uint8

const (
	creating phase = iota
	running
	destroying
)

type inst struct {
	profile, start, job int
	phase               phase
}

type gpu struct {
	model *geometry.Model
	state geometry.State
	insts []*inst
}

type job struct {
	trace.Job
	done     float64 // work completed before the current run
	runFrom  float64 // when the current run started making progress
	queuedAt float64
	waited   float64
	version  int
	gpu      int
	in       *inst
	finished float64
	complete bool
}

type kind uint8

const (
	arrive kind = iota
	ready
	finish
	freed
)

type event struct {
	t       float64
	seq     int
	kind    kind
	job     int
	gpu     int
	in      *inst
	version int
}

type events []event

func (e events) Len() int { return len(e) }
func (e events) Less(i, j int) bool {
	return e[i].t < e[j].t || e[i].t == e[j].t && e[i].seq < e[j].seq
}
func (e events) Swap(i, j int) { e[i], e[j] = e[j], e[i] }
func (e *events) Push(x any)   { *e = append(*e, x.(event)) }
func (e *events) Pop() any {
	old := *e
	x := old[len(old)-1]
	*e = old[:len(old)-1]
	return x
}

type engine struct {
	cfg   Config
	cl    cluster
	gpus  []gpu
	jobs  []job
	queue []int
	ev    events
	seq   int
	now   float64
	begin float64 // measurement window is [begin, end]
	end   float64

	runningGB, allocGB, fragSum float64
	usefulGBs, allocGBs, fragT  float64

	res Result
}

func (e *engine) push(ev event) {
	ev.seq = e.seq
	e.seq++
	heap.Push(&e.ev, ev)
}

// Run simulates jobs, which must be sorted by arrival, on the configured cluster.
func Run(cfg Config, jobs []trace.Job) (Result, error) { return simulate(cfg, jobs, nil) }

// simulate calls check, if not nil, after every step; tests use it to assert invariants.
func simulate(cfg Config, jobs []trace.Job, check func(*engine)) (Result, error) {
	cl, err := cfg.build()
	if err != nil {
		return Result{}, err
	}
	e := &engine{cfg: cfg, cl: cl, end: math.Inf(1)}
	for _, m := range cl.models {
		e.gpus = append(e.gpus, gpu{model: m})
	}
	e.jobs = make([]job, len(jobs))
	for i, j := range jobs {
		if i > 0 && j.Arrival < jobs[i-1].Arrival {
			return Result{}, errors.New("jobs must be sorted by arrival")
		}
		if !finite(j.Arrival) || !finite(j.Duration) || !finite(j.MemoryGB) || j.Duration < 0 || j.MemoryGB < 0 {
			return Result{}, fmt.Errorf("job %s: arrival, duration and memory must be finite, duration and memory not negative", j.ID)
		}
		e.jobs[i] = job{Job: j}
		e.push(event{t: j.Arrival, kind: arrive, job: i})
	}
	if n := len(jobs); n > 0 {
		e.begin, e.now = jobs[0].Arrival, jobs[0].Arrival
		if jobs[n-1].Arrival > e.begin {
			e.end = jobs[n-1].Arrival
		}
	}
	e.res.Jobs = len(jobs)

	for len(e.ev) > 0 {
		t := e.ev[0].t
		if !finite(t) {
			return Result{}, errors.New("simulated time overflowed")
		}
		e.advance(t)
		for len(e.ev) > 0 && e.ev[0].t == t {
			e.handle(heap.Pop(&e.ev).(event))
			e.res.Events++
		}
		e.schedule()
		if check != nil {
			check(e)
		}
	}
	return e.result(), nil
}

func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

func (e *engine) advance(t float64) {
	if dt := min(t, e.end) - min(e.now, e.end); dt > 0 {
		e.usefulGBs += dt * e.runningGB
		e.allocGBs += dt * e.allocGB
		e.fragT += dt * e.fragSum / float64(len(e.gpus))
	}
	e.now = t
}

func (e *engine) handle(ev event) {
	switch ev.kind {
	case arrive:
		j := &e.jobs[ev.job]
		if !e.placeable(j) {
			e.res.Rejected++
			return
		}
		j.queuedAt = e.now
		e.queue = append(e.queue, ev.job)
	case ready:
		j := &e.jobs[ev.job]
		j.in.phase = running
		j.runFrom = e.now
		e.runningGB += j.MemoryGB
		e.push(event{t: e.now + j.Duration - j.done, kind: finish, job: ev.job, version: j.version})
	case finish:
		j := &e.jobs[ev.job]
		if ev.version != j.version {
			return
		}
		j.finished, j.complete = e.now, true
		e.res.Completed++
		e.runningGB -= j.MemoryGB
		e.release(j.gpu, j.in)
		j.in = nil
	case freed:
		g := &e.gpus[ev.gpu]
		for i, in := range g.insts {
			if in == ev.in {
				g.insts = append(g.insts[:i], g.insts[i+1:]...)
				break
			}
		}
		e.setState(ev.gpu, g.state.Without(g.model.Profiles[ev.in.profile], ev.in.start))
		e.allocGB -= g.model.Profiles[ev.in.profile].MemoryGB
	}
}

func (e *engine) release(g int, in *inst) {
	in.phase, in.job = destroying, -1
	e.push(event{t: e.now + e.cfg.Costs.Destroy, kind: freed, gpu: g, in: in})
}

func (e *engine) placeable(j *job) bool {
	for _, m := range e.cl.models {
		if len(m.Candidates(j.MemoryGB, j.MinSM)) > 0 {
			return true
		}
	}
	return false
}

func (e *engine) setState(g int, s geometry.State) {
	m := e.gpus[g].model
	e.fragSum += m.FragCost(s) - m.FragCost(e.gpus[g].state)
	e.gpus[g].state = s
}

func (e *engine) snapshot() planner.Cluster {
	c := make(planner.Cluster, len(e.gpus))
	for i, g := range e.gpus {
		c[i] = planner.GPU{Model: g.model, State: g.state}
		for _, in := range g.insts {
			pi := planner.Instance{Profile: in.profile, Start: in.start, Busy: in.phase != running}
			if in.job >= 0 {
				j := &e.jobs[in.job]
				pi.Job, pi.Class, pi.MemoryGB = j.ID, j.Class, j.MemoryGB
			}
			c[i].Instances = append(c[i].Instances, pi)
		}
	}
	return c
}

func (e *engine) schedule() {
	if len(e.queue) == 0 {
		return
	}
	reqs := make([]planner.Request, len(e.queue))
	for i, ji := range e.queue {
		j := &e.jobs[ji]
		reqs[i] = planner.Request{ID: j.ID, MemoryGB: j.MemoryGB, MinSM: j.MinSM, Class: j.Class, Waiting: e.now - j.queuedAt}
	}
	assigned := e.cl.replan.Plan(e.snapshot(), reqs)
	if len(assigned) == 0 {
		return
	}
	taken := make(map[int]bool, len(assigned))
	for _, a := range assigned {
		ji := e.queue[a.Request]
		taken[a.Request] = true
		e.start(ji, a.Placement)
	}
	kept := e.queue[:0]
	for i, ji := range e.queue {
		if !taken[i] {
			kept = append(kept, ji)
		}
	}
	e.queue = kept
}

func (e *engine) start(ji int, p planner.Placement) {
	j := &e.jobs[ji]
	g := &e.gpus[p.GPU]
	in := &inst{profile: p.Profile, start: p.Start, job: ji, phase: creating}
	g.insts = append(g.insts, in)
	e.setState(p.GPU, g.state.With(g.model.Profiles[p.Profile], p.Start))
	e.allocGB += g.model.Profiles[p.Profile].MemoryGB
	j.waited += e.now - j.queuedAt
	j.gpu, j.in = p.GPU, in
	e.push(event{t: e.now + e.cfg.Costs.Create, kind: ready, job: ji})
}

func (e *engine) result() Result {
	r := e.res
	window := min(e.end, e.now) - e.begin
	if window > 0 {
		r.UsefulUtil = e.usefulGBs / (window * e.cl.capacity)
		r.AllocUtil = e.allocGBs / (window * e.cl.capacity)
		r.Frag = e.fragT / window
	}
	var waits, jcts []float64
	bySize := map[string][]float64{}
	first := e.cl.models[0]
	for _, j := range e.jobs {
		if !j.complete {
			continue
		}
		waits = append(waits, j.waited)
		jcts = append(jcts, j.finished-j.Arrival)
		label := "other"
		if c := first.Candidates(j.MemoryGB, j.MinSM); len(c) > 0 {
			label = fmt.Sprintf("%d/8", first.Profiles[c[0]].MemSlices)
		}
		bySize[label] = append(bySize[label], j.waited)
		r.Makespan = max(r.Makespan, j.finished)
	}
	r.Wait, r.JCT = metrics.Summarize(waits), metrics.Summarize(jcts)
	r.WaitBySize = map[string]metrics.Summary{}
	for k, v := range bySize {
		r.WaitBySize[k] = metrics.Summarize(v)
	}
	return r
}

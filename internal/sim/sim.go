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

// Defrag enables L3 once a request has waited After seconds, at most once per Cooldown.
type Defrag struct {
	After    float64 `json:"after"`
	Cooldown float64 `json:"cooldown"`
	MaxCost  float64 `json:"maxCost"`  // GB·s; 0 means no limit
	MaxMoves int     `json:"maxMoves"` // per job
	Evict    bool    `json:"evict"`    // send jobs with nowhere to go back to the queue
}

type Config struct {
	Cluster      []Pool   `json:"cluster"`
	Workload     Workload `json:"workload"`
	Placement    string   `json:"placement"`
	Order        string   `json:"order"`
	ReserveAfter float64  `json:"reserveAfter"`
	Defrag       Defrag   `json:"defrag"`
	Costs        Costs    `json:"costs"`
	Seed         uint64   `json:"seed"`
}

type Result struct {
	Jobs        int                        `json:"jobs"`
	Completed   int                        `json:"completed"`
	Rejected    int                        `json:"rejected"`
	UsefulUtil  float64                    `json:"usefulUtil"` // requested GB·s of running jobs, less lost work / capacity GB·s
	AllocUtil   float64                    `json:"allocUtil"`  // GB·s of existing instances / capacity GB·s
	Frag        float64                    `json:"frag"`       // time-weighted mean FragCost
	Wait        metrics.Summary            `json:"wait"`
	WaitBySize  map[string]metrics.Summary `json:"waitBySize"`
	JCT         metrics.Summary            `json:"jct"`
	Makespan    float64                    `json:"makespan"`
	Events      int                        `json:"events"`
	Defrags     int                        `json:"defrags"`
	Migrations  int                        `json:"migrations"`  // moves that kept the job's progress
	Preemptions int                        `json:"preemptions"` // moves that lost it back to a checkpoint
	Requeues    int                        `json:"requeues"`    // moves back to the queue
	MaxMoves    int                        `json:"maxMoves"`    // most moves suffered by one job
	MoveCost    float64                    `json:"moveCost"`    // GB·s, as the planner estimated it
	LostWork    float64                    `json:"lostWork"`    // GB·s of progress thrown away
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
	k, d := c.Costs, c.Defrag
	if d.After > 0 && d.MaxMoves < 1 {
		return cl, errors.New("defrag.maxMoves must be at least 1, or jobs can be moved forever")
	}
	for _, v := range []float64{k.Create, k.Destroy, k.MoveGBps, k.Restart, c.ReserveAfter, d.After, d.Cooldown, d.MaxCost} {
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
	startup  float64 // restart or restore time added to its next start
	dumped   float64 // when its checkpoint is written; a restore cannot start before
	moves    int
}

type pending struct {
	job int
	at  planner.Placement
}

type kind uint8

const (
	arrive kind = iota
	ready
	finish
	freed
	tick // a queued job crosses a waiting threshold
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

	pending    []pending // requests waiting for L3 moves to free their target
	lastDefrag float64
	tickAt     float64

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
	e := &engine{cfg: cfg, cl: cl, end: math.Inf(1), lastDefrag: math.Inf(-1), tickAt: math.Inf(1)}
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
		e.jobs[i] = job{Job: j, dumped: math.Inf(-1)}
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
		if ev.version != j.version {
			return
		}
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
	case tick:
		if ev.t == e.tickAt {
			e.tickAt = math.Inf(1)
		}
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
		e.startPending()
	}
}

func (e *engine) release(g int, in *inst) { e.releaseAfter(g, in, 0) }

func (e *engine) releaseAfter(g int, in *inst, delay float64) {
	in.phase, in.job = destroying, -1
	e.push(event{t: e.now + delay + e.cfg.Costs.Destroy, kind: freed, gpu: g, in: in})
}

func (e *engine) startPending() {
	kept := e.pending[:0]
	for _, p := range e.pending {
		g := e.gpus[p.at.GPU]
		if g.model.Fits(g.state, p.at.Profile, p.at.Start) {
			e.start(p.job, p.at)
		} else {
			kept = append(kept, p)
		}
	}
	e.pending = kept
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
				pi.Job, pi.Class, pi.MemoryGB, pi.Moves = j.ID, j.Class, j.MemoryGB, j.moves
				pi.Lost = lost(j, e.progress(j))
			}
			c[i].Instances = append(c[i].Instances, pi)
		}
	}
	for _, p := range e.pending {
		m := e.gpus[p.at.GPU].model
		c[p.at.GPU].Reserved |= m.Profiles[p.at.Profile].Mask(p.at.Start)
	}
	return c
}

func (e *engine) progress(j *job) float64 { return j.done + max(0, e.now-j.runFrom) }

// lost is the work since the last checkpoint; without checkpoints a job restarts from scratch.
func lost(j *job, progress float64) float64 {
	if j.Checkpoint <= 0 {
		return progress
	}
	return progress - j.Checkpoint*math.Floor(progress/j.Checkpoint)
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
	taken := make(map[int]bool, len(assigned))
	for _, a := range assigned {
		taken[a.Request] = true
		e.start(e.queue[a.Request], a.Placement)
	}
	kept := e.queue[:0]
	for i, ji := range e.queue {
		if !taken[i] {
			kept = append(kept, ji)
		}
	}
	e.queue = kept
	e.defrag()
	e.armTick()
}

// armTick wakes the scheduler when the next queued job crosses ReserveAfter or Defrag.After.
func (e *engine) armTick() {
	next := math.Inf(1)
	for _, ji := range e.queue {
		q := e.jobs[ji].queuedAt
		for _, d := range []float64{e.cfg.ReserveAfter, e.cfg.Defrag.After} {
			if d > 0 && q+d > e.now {
				next = min(next, q+d)
			}
		}
	}
	if d := e.cfg.Defrag; d.After > 0 && len(e.queue) > 0 && e.lastDefrag+d.Cooldown > e.now {
		next = min(next, e.lastDefrag+d.Cooldown)
	}
	if next < e.tickAt {
		e.tickAt = next
		e.push(event{t: next, kind: tick})
	}
}

// defrag runs L3 for the oldest request that has waited long enough.
func (e *engine) defrag() {
	d := e.cfg.Defrag
	if d.After <= 0 || e.now < e.lastDefrag+d.Cooldown {
		return
	}
	for qi, ji := range e.queue {
		j := &e.jobs[ji]
		if e.now < j.queuedAt+d.After {
			continue
		}
		k := e.cfg.Costs
		pl := planner.Defrag{MaxCost: d.MaxCost, MaxMoves: d.MaxMoves, Evict: d.Evict,
			Costs: planner.Costs{Create: k.Create, MoveGBps: k.MoveGBps, Restart: k.Restart}}
		plan, ok := pl.Plan(e.snapshot(), planner.Request{ID: j.ID, MemoryGB: j.MemoryGB, MinSM: j.MinSM, Class: j.Class})
		if !ok {
			return
		}
		e.queue = append(e.queue[:qi], e.queue[qi+1:]...)
		e.pending = append(e.pending, pending{ji, plan.Target})
		e.apply(plan)
		e.lastDefrag = e.now
		e.res.Defrags++
		e.startPending()
		return
	}
}

func (e *engine) apply(plan planner.MovePlan) {
	insts := make([]*inst, len(plan.Moves))
	for i, mv := range plan.Moves {
		insts[i] = e.gpus[mv.GPU].insts[mv.Instance]
	}
	k := e.cfg.Costs
	for i, mv := range plan.Moves {
		in := insts[i]
		ji := in.job
		j := &e.jobs[ji]
		progress := e.progress(j)
		j.version++
		j.moves++
		e.runningGB -= j.MemoryGB
		e.res.MaxMoves = max(e.res.MaxMoves, j.moves)
		e.res.MoveCost += mv.Cost
		switch {
		case mv.To != nil && j.Class == planner.Migratable:
			secs := j.MemoryGB / k.MoveGBps
			j.done = progress
			e.releaseAfter(mv.GPU, in, secs)
			e.place(ji, *mv.To)
			e.push(event{t: e.now + max(secs, k.Create) + secs, kind: ready, job: ji, version: j.version})
			e.res.Migrations++
		case mv.To != nil:
			e.preempt(j, progress)
			e.release(mv.GPU, in)
			e.place(ji, *mv.To)
			e.push(event{t: e.now + k.Create + k.Restart, kind: ready, job: ji, version: j.version})
		case j.Class == planner.Migratable:
			secs := j.MemoryGB / k.MoveGBps
			j.done, j.startup, j.dumped = progress, secs, e.now+secs
			e.releaseAfter(mv.GPU, in, secs)
			e.requeue(ji)
			e.res.Migrations++
		default:
			e.preempt(j, progress)
			j.startup = k.Restart
			e.release(mv.GPU, in)
			e.requeue(ji)
		}
	}
}

func (e *engine) preempt(j *job, progress float64) {
	l := lost(j, progress)
	j.done = progress - l
	e.res.LostWork += l * j.MemoryGB
	if dt := min(e.now, e.end) - max(e.now-l, e.begin); dt > 0 {
		e.usefulGBs -= dt * j.MemoryGB // the lost work was not useful after all
	}
	e.res.Preemptions++
}

func (e *engine) requeue(ji int) {
	e.res.Requeues++
	e.jobs[ji].in = nil
	e.jobs[ji].queuedAt = e.now
	i, _ := slices.BinarySearch(e.queue, ji)
	e.queue = slices.Insert(e.queue, i, ji)
}

func (e *engine) start(ji int, p planner.Placement) {
	j := &e.jobs[ji]
	if j.in != nil || j.complete {
		panic(fmt.Sprintf("sim: job %s started twice", j.ID))
	}
	j.waited += e.now - j.queuedAt
	e.place(ji, p)
	e.push(event{t: max(e.now+e.cfg.Costs.Create, j.dumped) + j.startup, kind: ready, job: ji, version: j.version})
	j.startup = 0
}

// place creates the instance a job will run in.
func (e *engine) place(ji int, p planner.Placement) {
	g := &e.gpus[p.GPU]
	if !g.model.Fits(g.state, p.Profile, p.Start) {
		panic(fmt.Sprintf("sim: %s@%d does not fit GPU %d", g.model.Profiles[p.Profile].Name, p.Start, p.GPU))
	}
	in := &inst{profile: p.Profile, start: p.Start, job: ji, phase: creating}
	g.insts = append(g.insts, in)
	e.setState(p.GPU, g.state.With(g.model.Profiles[p.Profile], p.Start))
	e.allocGB += g.model.Profiles[p.Profile].MemoryGB
	e.jobs[ji].gpu, e.jobs[ji].in = p.GPU, in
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

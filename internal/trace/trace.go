package trace

import (
	"encoding/csv"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"

	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

type Job struct {
	ID         string
	Arrival    float64 // seconds
	Duration   float64 // seconds of work on an uninterrupted partition
	MemoryGB   float64
	MinSM      int
	Class      planner.Class
	Checkpoint float64 // seconds between checkpoints; 0 means none
}

var header = []string{"id", "arrival", "duration", "memory_gb", "min_sm", "class", "checkpoint"}

func WriteCSV(w io.Writer, jobs []Job) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(header); err != nil {
		return err
	}
	f := func(x float64) string { return strconv.FormatFloat(x, 'g', -1, 64) }
	for _, j := range jobs {
		if err := cw.Write([]string{j.ID, f(j.Arrival), f(j.Duration), f(j.MemoryGB),
			strconv.Itoa(j.MinSM), j.Class.String(), f(j.Checkpoint)}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// ReadCSV reads jobs written by WriteCSV and returns them sorted by arrival.
func ReadCSV(r io.Reader) ([]Job, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = len(header)
	rows, err := cr.ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || !slices.Equal(rows[0], header) {
		return nil, fmt.Errorf("trace: want header %v", header)
	}
	jobs := make([]Job, 0, len(rows)-1)
	for n, row := range rows[1:] {
		j, err := parseRow(row)
		if err != nil {
			return nil, fmt.Errorf("trace: line %d: %w", n+2, err)
		}
		jobs = append(jobs, j)
	}
	slices.SortStableFunc(jobs, func(a, b Job) int {
		switch {
		case a.Arrival < b.Arrival:
			return -1
		case a.Arrival > b.Arrival:
			return 1
		}
		return 0
	})
	return jobs, nil
}

func parseRow(row []string) (Job, error) {
	j := Job{ID: row[0]}
	var err error
	num := func(s, name string, min float64) float64 {
		if err != nil {
			return 0
		}
		var v float64
		v, err = strconv.ParseFloat(s, 64)
		if err == nil && (math.IsNaN(v) || math.IsInf(v, 0) || v < min) {
			err = fmt.Errorf("%s %q out of range", name, s)
		}
		return v
	}
	j.Arrival = num(row[1], "arrival", 0)
	j.Duration = num(row[2], "duration", 0)
	j.MemoryGB = num(row[3], "memory_gb", 0)
	j.Checkpoint = num(row[6], "checkpoint", 0)
	if err != nil {
		return j, err
	}
	if j.MinSM, err = strconv.Atoi(row[4]); err != nil || j.MinSM < 0 {
		return j, fmt.Errorf("min_sm %q is not a count of compute slices", row[4])
	}
	if j.MemoryGB == 0 {
		return j, fmt.Errorf("memory_gb must be positive")
	}
	j.Class, err = planner.ParseClass(row[5])
	return j, err
}

type Weighted struct {
	Value  float64 `json:"value"`
	Weight float64 `json:"weight"`
}

// Synthetic generates Poisson arrivals whose requested memory, on average, fills Load of the
// cluster's capacity.
type Synthetic struct {
	Jobs       int                `json:"jobs"`
	Load       float64            `json:"load"`
	MemoryGB   []Weighted         `json:"memoryGB"`
	Median     float64            `json:"medianDuration"` // seconds; durations are log-normal
	Sigma      float64            `json:"sigma"`
	Classes    map[string]float64 `json:"classes"` // class name -> weight; default all pinned
	Checkpoint float64            `json:"checkpoint"`
}

func (s Synthetic) Generate(rng *rand.Rand, capacityGB float64) ([]Job, error) {
	if s.Jobs <= 0 || s.Load <= 0 || s.Median <= 0 || s.Sigma < 0 || capacityGB <= 0 || len(s.MemoryGB) == 0 {
		return nil, fmt.Errorf("synthetic workload needs jobs, load, medianDuration and memoryGB")
	}
	meanMem, err := mean(s.MemoryGB)
	if err != nil {
		return nil, err
	}
	classes := []Weighted{{float64(planner.Pinned), 1}}
	if len(s.Classes) > 0 {
		classes = classes[:0]
		total := 0.0
		for _, name := range slices.Sorted(maps.Keys(s.Classes)) {
			c, err := planner.ParseClass(name)
			if err != nil {
				return nil, err
			}
			if w := s.Classes[name]; !(w >= 0) || math.IsInf(w, 0) {
				return nil, fmt.Errorf("class %s: weight %v invalid", name, w)
			}
			classes = append(classes, Weighted{float64(c), s.Classes[name]})
			total += s.Classes[name]
		}
		if total <= 0 {
			return nil, fmt.Errorf("class weights sum to zero")
		}
	}
	meanDur := s.Median * math.Exp(s.Sigma*s.Sigma/2)
	rate := s.Load * capacityGB / (meanMem * meanDur)
	if !(rate > 0) || math.IsInf(rate, 0) {
		return nil, fmt.Errorf("synthetic workload: load, memoryGB, medianDuration and sigma give an arrival rate of %v", rate)
	}
	jobs := make([]Job, s.Jobs)
	t := 0.0
	for i := range jobs {
		t += rng.ExpFloat64() / rate
		jobs[i] = Job{
			ID:         strconv.Itoa(i),
			Arrival:    t,
			Duration:   s.Median * math.Exp(s.Sigma*rng.NormFloat64()),
			MemoryGB:   pick(rng, s.MemoryGB),
			Class:      planner.Class(pick(rng, classes)),
			Checkpoint: s.Checkpoint,
		}
	}
	return jobs, nil
}

func mean(ws []Weighted) (float64, error) {
	var sum, total float64
	for _, w := range ws {
		if w.Weight < 0 || w.Value <= 0 && w.Weight > 0 {
			return 0, fmt.Errorf("weighted value %v/%v invalid", w.Value, w.Weight)
		}
		sum += w.Value * w.Weight
		total += w.Weight
	}
	if total <= 0 {
		return 0, fmt.Errorf("weights sum to zero")
	}
	return sum / total, nil
}

func pick(rng *rand.Rand, ws []Weighted) float64 {
	var total float64
	for _, w := range ws {
		total += w.Weight
	}
	x := rng.Float64() * total
	for _, w := range ws {
		if x < w.Weight {
			return w.Value
		}
		x -= w.Weight
	}
	return ws[len(ws)-1].Value
}

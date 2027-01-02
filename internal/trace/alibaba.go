package trace

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"

	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

type AlibabaStats struct {
	Rows           int
	Kept           int
	NoGPU          int // num_gpu == 0
	MultiGPU       int // num_gpu > 1: no single MIG instance can hold them
	NeverScheduled int // Pending pods with no scheduled_time
	Invalid        int // gpu_milli outside (0, 1000], or deletion not after scheduling
	Censored       int // kept, but still running when the trace ends
}

// ReadAlibaba2023 reads an openb_pod_list_*.csv of Alibaba's cluster-trace-gpu-v2023.
// A 1-GPU pod asks for gpu_milli/1000 of a GPU, taken here as that share of gpuMemoryGB.
// It holds the GPU from scheduled_time to deletion_time, whatever its final phase; BE
// (best-effort) pods are preemptible, LS, Burstable and Guaranteed pods are pinned.
func ReadAlibaba2023(r io.Reader, gpuMemoryGB float64) ([]Job, AlibabaStats, error) {
	var st AlibabaStats
	if !(gpuMemoryGB > 0) || math.IsInf(gpuMemoryGB, 0) {
		return nil, st, fmt.Errorf("alibaba: gpu memory must be positive")
	}
	cr := csv.NewReader(r)
	head, err := cr.Read()
	if err != nil {
		return nil, st, fmt.Errorf("alibaba: header: %w", err)
	}
	col := map[string]int{}
	for _, name := range []string{"name", "num_gpu", "gpu_milli", "qos", "creation_time", "deletion_time", "scheduled_time"} {
		i := slices.Index(head, name)
		if i < 0 {
			return nil, st, fmt.Errorf("alibaba: missing column %q", name)
		}
		col[name] = i
	}

	type row struct {
		job      Job
		deletion float64
	}
	var rows []row
	end, first := 0.0, -1.0
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, st, fmt.Errorf("alibaba: %w", err)
		}
		st.Rows++
		num := func(name string) (float64, error) {
			v, err := strconv.ParseFloat(rec[col[name]], 64)
			if err == nil && (math.IsNaN(v) || math.IsInf(v, 0)) {
				err = errors.New("not finite")
			}
			if err != nil {
				return 0, fmt.Errorf("alibaba: line %d: %s: %w", line, name, err)
			}
			return v, nil
		}
		gpus, err := num("num_gpu")
		if err != nil {
			return nil, st, err
		}
		created, err := num("creation_time")
		if err != nil {
			return nil, st, err
		}
		deleted, err := num("deletion_time")
		if err != nil {
			return nil, st, err
		}
		if first < 0 || created < first {
			first = created
		}
		end = max(end, deleted)
		switch {
		case gpus == 0:
			st.NoGPU++
			continue
		case gpus > 1:
			st.MultiGPU++
			continue
		case rec[col["scheduled_time"]] == "":
			st.NeverScheduled++
			continue
		}
		milli, err := num("gpu_milli")
		if err != nil {
			return nil, st, err
		}
		scheduled, err := num("scheduled_time")
		if err != nil {
			return nil, st, err
		}
		if gpus != 1 || milli <= 0 || milli > 1000 || deleted <= scheduled {
			st.Invalid++
			continue
		}
		class := planner.Pinned
		if rec[col["qos"]] == "BE" {
			class = planner.Preemptible
		}
		rows = append(rows, row{Job{
			ID:       rec[col["name"]],
			Arrival:  created,
			Duration: deleted - scheduled,
			MemoryGB: milli / 1000 * gpuMemoryGB,
			Class:    class,
		}, deleted})
	}

	jobs := make([]Job, len(rows))
	for i, r := range rows {
		if r.deletion == end {
			st.Censored++
		}
		r.job.Arrival -= first
		jobs[i] = r.job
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
	st.Kept = len(jobs)
	return jobs, st, nil
}

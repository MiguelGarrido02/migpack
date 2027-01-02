// Command migpack-sim runs migpack's planning policies against simulated workloads.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/MiguelGarrido02/migpack/internal/sim"
	"github.com/MiguelGarrido02/migpack/internal/trace"
)

const usage = `usage:
  migpack-sim run [-j workers] [-o results.jsonl] experiment.yaml
  migpack-sim trace alibaba-2023 [-gpu-memory GB] -o jobs.csv openb_pod_list.csv
  migpack-sim trace synthetic -o jobs.csv experiment.yaml
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = run(os.Args[2:], os.Stdout)
	case "trace":
		err = convert(os.Args[2:], os.Stderr)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "migpack-sim:", err)
		os.Exit(1)
	}
}

type record struct {
	Params []sim.Param `json:"params"`
	Seed   uint64      `json:"seed"`
	Hash   string      `json:"hash"`
	Commit string      `json:"commit"`
	Config sim.Config  `json:"config"`
	Result sim.Result  `json:"result"`
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	workers := fs.Int("j", runtime.NumCPU(), "parallel runs")
	out := fs.String("o", "", "write one JSON record per run to this file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("run needs exactly one experiment file")
	}
	path := fs.Arg(0)
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	x, err := sim.ParseExperiment(data)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	runs, err := x.Cases()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	records := make([]record, len(runs))
	errs := make([]error, len(runs))
	next := make(chan int)
	var wg sync.WaitGroup
	for range max(1, *workers) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				r := runs[i]
				var res sim.Result
				jobs, err := r.Config.Jobs(filepath.Dir(path))
				if err == nil {
					res, err = sim.Run(r.Config, jobs)
				}
				records[i] = record{r.Params, r.Config.Seed, r.Config.Hash(), commit(), r.Config, res}
				errs[i] = err
			}
		}()
	}
	for i := range runs {
		next <- i
	}
	close(next)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}

	if *out != "" {
		if err := writeRecords(*out, records); err != nil {
			return err
		}
	}
	report(stdout, records)
	return nil
}

func writeRecords(path string, records []record) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, r := range records {
		if err := enc.Encode(r); err != nil {
			f.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// report prints one row per parameter combination, averaged over seeds.
func report(w io.Writer, records []record) {
	type row struct {
		params []sim.Param
		rs     []sim.Result
	}
	var rows []*row
	index := map[string]*row{}
	for _, r := range records {
		k := fmt.Sprint(r.Params)
		if index[k] == nil {
			index[k] = &row{params: r.Params}
			rows = append(rows, index[k])
		}
		index[k].rs = append(index[k].rs, r.Result)
	}
	type column struct {
		name  string
		cell  func(rs []sim.Result) string
		moves bool // shown only when some run moved jobs
	}
	mean := func(rs []sim.Result, f func(sim.Result) float64) float64 {
		s := 0.0
		for _, x := range rs {
			s += f(x)
		}
		return s / float64(len(rs))
	}
	pct := func(f func(sim.Result) float64) func([]sim.Result) string {
		return func(rs []sim.Result) string { return fmt.Sprintf("%.1f%%", 100*mean(rs, f)) }
	}
	dur := func(f func(sim.Result) float64) func([]sim.Result) string {
		return func(rs []sim.Result) string { return duration(mean(rs, f)) }
	}
	num := func(format string, f func(sim.Result) float64) func([]sim.Result) string {
		return func(rs []sim.Result) string { return fmt.Sprintf(format, mean(rs, f)) }
	}
	all := []column{
		{"runs", func(rs []sim.Result) string { return fmt.Sprint(len(rs)) }, false},
		{"useful util", pct(func(x sim.Result) float64 { return x.UsefulUtil }), false},
		{"alloc util", pct(func(x sim.Result) float64 { return x.AllocUtil }), false},
		{"frag", num("%.3f", func(x sim.Result) float64 { return x.Frag }), false},
		{"wait p50", dur(func(x sim.Result) float64 { return x.Wait.P50 }), false},
		{"wait p95", dur(func(x sim.Result) float64 { return x.Wait.P95 }), false},
		{"wait p99", dur(func(x sim.Result) float64 { return x.Wait.P99 }), false},
		{"8/8 wait p95", dur(func(x sim.Result) float64 { return x.WaitBySize["8/8"].P95 }), false},
		{"jct p50", dur(func(x sim.Result) float64 { return x.JCT.P50 }), false},
		{"migrations", num("%.0f", func(x sim.Result) float64 { return float64(x.Migrations) }), true},
		{"preemptions", num("%.0f", func(x sim.Result) float64 { return float64(x.Preemptions) }), true},
		{"lost GB·h", num("%.0f", func(x sim.Result) float64 { return x.LostWork / 3600 }), true},
		{"rejected", num("%.0f", func(x sim.Result) float64 { return float64(x.Rejected) }), false},
	}
	moved := slices.ContainsFunc(records, func(r record) bool { return r.Result.Migrations+r.Result.Preemptions > 0 })
	var head []string
	if len(rows) > 0 {
		for _, p := range rows[0].params {
			head = append(head, p.Key)
		}
	}
	var cols []column
	for _, c := range all {
		if moved || !c.moves {
			cols = append(cols, c)
			head = append(head, c.name)
		}
	}
	fmt.Fprintln(w, "| "+strings.Join(head, " | ")+" |")
	fmt.Fprintln(w, "|"+strings.Repeat(" --- |", len(head)))
	for _, r := range rows {
		var cells []string
		for _, p := range r.params {
			cells = append(cells, fmt.Sprint(p.Value))
		}
		for _, c := range cols {
			cells = append(cells, c.cell(r.rs))
		}
		fmt.Fprintln(w, "| "+strings.Join(cells, " | ")+" |")
	}
}

func duration(s float64) string {
	switch {
	case s < 120:
		return fmt.Sprintf("%.0fs", s)
	case s < 7200:
		return fmt.Sprintf("%.0fm", s/60)
	}
	return fmt.Sprintf("%.1fh", s/3600)
}

func commit() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	rev, dirty := "unknown", ""
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "-dirty"
			}
		}
	}
	return rev + dirty
}

func convert(args []string, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "alibaba-2023" && args[0] != "synthetic" {
		return errors.New("trace: the formats are alibaba-2023 and synthetic")
	}
	fs := flag.NewFlagSet("trace", flag.ContinueOnError)
	gpuMem := fs.Float64("gpu-memory", 32, "GB of the trace's GPUs; gpu_milli is a fraction of it")
	out := fs.String("o", "", "output CSV")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 1 || *out == "" {
		return errors.New("trace needs -o and exactly one input file")
	}
	var jobs []trace.Job
	var err error
	if args[0] == "synthetic" {
		jobs, err = generated(fs.Arg(0))
	} else {
		jobs, err = alibaba(fs.Arg(0), *gpuMem, stderr)
	}
	if err != nil {
		return err
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	if err := trace.WriteCSV(f, jobs); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func alibaba(path string, gpuMem float64, stderr io.Writer) ([]trace.Job, error) {
	in, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	jobs, stats, err := trace.ReadAlibaba2023(in, gpuMem)
	if err == nil {
		fmt.Fprintf(stderr, "%+v\n", stats)
	}
	return jobs, err
}

// generated is the workload of the experiment's first run, with its first seed.
func generated(path string) ([]trace.Job, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	x, err := sim.ParseExperiment(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	runs, err := x.Cases()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return runs[0].Config.Jobs(filepath.Dir(path))
}

// Command migpack-probe measures, on a GPU host, what migpack's simulator assumes about MIG:
// where each profile may start (E1) and how long reconfiguring takes (E2, E3).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/NVIDIA/go-nvml/pkg/nvml"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock/dgxa100"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock/dgxb200"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock/dgxh100"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock/dgxh200"
	"github.com/NVIDIA/go-nvml/pkg/nvml/mock/server"

	"github.com/MiguelGarrido02/migpack/internal/metrics"
	"github.com/MiguelGarrido02/migpack/internal/probe"
)

const usage = `usage:
  migpack-probe placements [-mock a100|h100|h200|b200]
  migpack-probe reconfig [-gpu N] [-n 30] [-targets 3g.40gb@4,1g.10gb@6] [-mock ...]`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "migpack-probe:", err)
		os.Exit(1)
	}
}

var mocks = map[string]func() *server.Server{"a100": dgxa100.New, "h100": dgxh100.New, "h200": dgxh200.New, "b200": dgxb200.New}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	mock := fs.String("mock", "", "use NVIDIA's mock of a DGX instead of the driver, for a dry run")
	gpu := fs.Int("gpu", 0, "index of the GPU to reconfigure")
	n := fs.Int("n", 30, "cycles per target")
	targets := fs.String("targets", "", "PROFILE@START list; each profile at its first start by default")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New(usage)
	}
	lib, name, err := open(*mock)
	if err != nil {
		return err
	}
	defer lib.Shutdown()
	enc := json.NewEncoder(os.Stdout)
	switch args[0] {
	case "placements":
		count, ret := lib.DeviceGetCount()
		if ret != nvml.SUCCESS {
			return fmt.Errorf("count GPUs: %v", ret)
		}
		for i := range count {
			r, err := probe.Placements(lib, i, name)
			if err != nil {
				return err
			}
			if err := enc.Encode(r); err != nil {
				return err
			}
		}
		return nil
	case "reconfig":
		var ts []probe.Target
		if *targets != "" {
			if ts, err = probe.ParseTargets(*targets); err != nil {
				return err
			}
		}
		if *n < 1 {
			return errors.New("-n must be at least 1")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		stats := map[string]*[4][]float64{}
		var order []string
		failed := 0
		err := probe.Reconfig(ctx, lib, *gpu, ts, *n, name, func(s probe.Step) {
			_ = enc.Encode(s)
			if s.Err != "" {
				failed++
				return
			}
			k := fmt.Sprintf("%s@%d", s.Profile, s.Start)
			if stats[k] == nil {
				stats[k] = &[4][]float64{}
				order = append(order, k)
			}
			for i, v := range []float64{s.CreateGI, s.CreateCI, s.DestroyCI, s.DestroyGI} {
				stats[k][i] = append(stats[k][i], v)
			}
		})
		for _, k := range order {
			st := stats[k]
			b, _ := json.Marshal(map[string]any{"target": k, "ms": map[string]metrics.Summary{
				"createGI": metrics.Summarize(st[0]), "createCI": metrics.Summarize(st[1]),
				"destroyCI": metrics.Summarize(st[2]), "destroyGI": metrics.Summarize(st[3]),
			}})
			fmt.Fprintln(os.Stderr, string(b))
		}
		if err == nil && failed > 0 {
			err = fmt.Errorf("%d cycles failed; see their err field", failed)
		}
		return err
	}
	return errors.New(usage)
}

func open(mock string) (nvml.Interface, probe.Namer, error) {
	if mock != "" {
		m, ok := mocks[mock]
		if !ok {
			return nil, nil, fmt.Errorf("no mock %q", mock)
		}
		s := m()
		for _, d := range s.Devices {
			d.(*server.Device).MigMode = nvml.DEVICE_MIG_ENABLE
		}
		// The mocks implement no v3 profile info, so names come from the profile's size.
		return s, func(nvml.Device, int) string { return "" }, nil
	}
	lib := nvml.New()
	if ret := lib.Init(); ret != nvml.SUCCESS {
		return nil, nil, fmt.Errorf("load NVML: %v; is the NVIDIA driver installed?", ret)
	}
	return lib, probe.NVMLName, nil
}

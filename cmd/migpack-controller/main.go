// Command migpack-controller places MIG claims on exact partitions, replans the queue on every
// change and, when a job has waited too long, evicts preemptible jobs to make room for it.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/MiguelGarrido02/migpack/internal/controller"
	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "migpack-controller:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		kubeconfig   = flag.String("kubeconfig", "", "kubeconfig file; by default $KUBECONFIG, ~/.kube/config or in-cluster")
		driver       = flag.String("driver", "gpu.nvidia.com", "DRA driver that publishes MIG devices")
		class        = flag.String("device-class", "mig.nvidia.com", "device class of the claims to allocate")
		placement    = flag.String("placement", "bestfit", "placement policy: firstfit, bestfit, minfrag or maxreach")
		order        = flag.String("order", "fifo", "queue order: fifo or largest")
		reserveAfter = flag.Duration("reserve-after", 0, "reserve room for a job waiting this long; 0 disables")
		defragAfter  = flag.Duration("defrag-after", 30*time.Minute, "evict preemptible jobs for a job waiting this long; 0 disables")
		cooldown     = flag.Duration("cooldown", time.Minute, "minimum time between two defragmentations")
		maxMoves     = flag.Int("max-moves", 2, "times one job may be evicted")
		maxCost      = flag.Float64("max-cost", 0, "largest eviction cost in GB·s of lost work; 0 means no limit")
		restart      = flag.Duration("restart", time.Minute, "time an evicted job takes to restart")
		evict        = flag.Bool("evict", false, "also evict jobs that have nowhere else to fit")
		resync       = flag.Duration("resync", 10*time.Second, "reconcile at least this often")
		debug        = flag.Bool("v", false, "debug logging")
	)
	flag.Parse()

	pol, err := planner.ParsePolicy(*placement)
	if err != nil {
		return err
	}
	ord, err := planner.ParseOrder(*order)
	if err != nil {
		return err
	}
	if *maxMoves < 1 || *resync <= 0 || *cooldown < 0 || *maxCost < 0 {
		return fmt.Errorf("max-moves must be at least 1, resync positive, cooldown and max-cost not negative")
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = *kubeconfig
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, nil).ClientConfig()
	if err != nil {
		return err
	}
	cfg.QPS, cfg.Burst = 50, 100 // kube-scheduler's; client-go's 5 allows under two placements a second
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	c := &controller.Controller{
		Client: client, Driver: *driver, DeviceClass: *class,
		Replan:      planner.Replan{Policy: pol, Order: ord, ReserveAfter: reserveAfter.Seconds()},
		Defrag:      planner.Defrag{MaxCost: *maxCost, MaxMoves: *maxMoves, Evict: *evict, Costs: planner.Costs{Restart: restart.Seconds()}},
		DefragAfter: *defragAfter, Cooldown: *cooldown,
		Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})),
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return c.Run(ctx, *resync)
}

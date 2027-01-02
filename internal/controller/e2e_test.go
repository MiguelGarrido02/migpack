//go:build e2e

// End-to-end tests against a running cluster whose MIG devices gpu-sim publishes, reached
// through the current kubeconfig. Run them on an otherwise idle cluster:
//
//	go test -tags e2e -count=1 ./internal/controller
package controller

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"

	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

func cluster(t *testing.T) kubernetes.Interface {
	t.Helper()
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), nil).ClientConfig()
	if err != nil {
		t.Skip("no cluster:", err)
	}
	client := kubernetes.NewForConfigOrDie(cfg)
	if _, err := client.Discovery().ServerVersion(); err != nil {
		t.Skip("no cluster:", err)
	}
	return client
}

func listState(t *testing.T, client kubernetes.Interface) State {
	t.Helper()
	ctx := context.Background()
	pods, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := client.ResourceV1().ResourceClaims("").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	rs, err := client.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return State{Pods: pods.Items, Claims: claims.Items, Slices: rs.Items, Nodes: nodes.Items}
}

// namespace creates a namespace holding migpack's claim template, deleted with the test.
func namespace(t *testing.T, client kubernetes.Interface) string {
	t.Helper()
	ctx := context.Background()
	ns := fmt.Sprintf("e2e-%d", time.Now().UnixNano())
	if _, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{})
		waitFor(t, 2*time.Minute, func() (bool, string) {
			_, err := client.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			return apierrors.IsNotFound(err), "namespace " + ns + " still there"
		})
	})
	tmpl := &resourceapi.ResourceClaimTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "migpack", Namespace: ns},
		Spec: resourceapi.ResourceClaimTemplateSpec{Spec: resourceapi.ResourceClaimSpec{Devices: resourceapi.DeviceClaim{
			Requests: []resourceapi.DeviceRequest{{Name: "gpu", Exactly: &resourceapi.ExactDeviceRequest{DeviceClassName: "mig.nvidia.com"}}},
		}}},
	}
	if _, err := client.ResourceV1().ResourceClaimTemplates(ns).Create(ctx, tmpl, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	return ns
}

func podSpec() corev1.PodSpec {
	return corev1.PodSpec{
		SchedulingGates: []corev1.PodSchedulingGate{{Name: Gate}},
		Tolerations:     []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
		ResourceClaims:  []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimTemplateName: ptr.To("migpack")}},
		Containers:      []corev1.Container{{Name: "c", Image: "busybox", Resources: corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: "gpu"}}}}},
	}
}

func submit(t *testing.T, client kubernetes.Interface, ns, name string, gb float64, class string) {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: map[string]string{AnnMemory: fmt.Sprint(gb), AnnClass: class}},
		Spec:       podSpec(),
	}
	if _, err := client.CoreV1().Pods(ns).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func start(t *testing.T, c *Controller) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- c.Run(ctx, 500*time.Millisecond) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

func newE2EController(client kubernetes.Interface) *Controller {
	return &Controller{
		Client: client, Driver: driver, DeviceClass: "mig.nvidia.com",
		Replan: planner.Replan{Policy: planner.BestFit},
		Log:    slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
}

// placements maps each of the namespace's pods to the device its claim holds.
func placements(st State, ns string) map[string]string {
	claims := map[string]string{}
	for _, cl := range st.Claims {
		if a := cl.Status.Allocation; cl.Namespace == ns && a != nil {
			claims[cl.Name] = a.Devices.Results[0].Pool + "/" + a.Devices.Results[0].Device
		}
	}
	out := map[string]string{}
	for _, p := range st.Pods {
		for _, s := range p.Status.ResourceClaimStatuses {
			if d := claims[ptr.Deref(s.ResourceClaimName, "")]; p.Namespace == ns && d != "" {
				out[p.Name] = d
			}
		}
	}
	return out
}

// checkLayout fails if two allocated MIG devices share a memory slice.
func checkLayout(t *testing.T, st State) {
	t.Helper()
	inv, _ := newInventory(st.Slices, driver)
	used := make([]uint8, len(inv.gpus))
	for _, cl := range st.Claims {
		if cl.Status.Allocation == nil {
			continue
		}
		for _, r := range cl.Status.Allocation.Devices.Results {
			d := inv.devices[deviceKey(r.Driver, r.Pool, r.Device)]
			if d == nil {
				continue
			}
			if used[d.at.GPU]&inv.mask(d) != 0 {
				t.Fatalf("%s/%s overlaps another allocation on %s", cl.Namespace, cl.Name, inv.gpus[d.at.GPU].id)
			}
			used[d.at.GPU] |= inv.mask(d)
		}
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		ok, why := cond()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(why)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// One random sequence of arrivals and deletions, fed both to the cluster and to the planner:
// after every step the cluster must hold exactly the placements the planner chose.
func TestE2EClusterMatchesPlanner(t *testing.T) {
	client := cluster(t)
	ns := namespace(t, client)
	st := listState(t, client)
	inv, _ := newInventory(st.Slices, driver)
	if len(inv.gpus) == 0 {
		t.Skip("no MIG devices published")
	}
	replay := newE2EController(client)
	replay.init()
	model, _ := replay.snapshot(inv, st, time.Now())
	start(t, newE2EController(client))

	rng := rand.New(rand.NewPCG(7, 7))
	sizes := []float64{5, 8, 10, 15, 20, 30, 40, 60, 80}
	var queue []planner.Request
	where := map[string]planner.Placement{}
	for step := range 60 {
		running := slices.Sorted(maps.Keys(where))
		if len(running) > 0 && rng.IntN(3) == 0 {
			name := running[rng.IntN(len(running))]
			p := where[name]
			g := &model[p.GPU]
			g.State = g.State.Without(g.Model.Profiles[p.Profile], p.Start)
			delete(where, name)
			if err := client.CoreV1().Pods(ns).Delete(context.Background(), name, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		} else {
			name := fmt.Sprintf("j-%03d", step)
			gb := sizes[rng.IntN(len(sizes))]
			queue = append(queue, planner.Request{ID: name, MemoryGB: gb})
			submit(t, client, ns, name, gb, "pinned")
		}
		var kept []planner.Request
		placed := map[int]bool{}
		for _, a := range replay.Replan.Plan(model, queue) {
			placed[a.Request] = true
			g := &model[a.GPU]
			g.State = g.State.With(g.Model.Profiles[a.Profile], a.Start)
			where[queue[a.Request].ID] = a.Placement
		}
		for i, r := range queue {
			if !placed[i] {
				kept = append(kept, r)
			}
		}
		queue = kept

		want := map[string]string{}
		for name, p := range where {
			want[name] = inv.at[p].pool + "/" + inv.at[p].name
		}
		waitFor(t, time.Minute, func() (bool, string) {
			got := placements(listState(t, client), ns)
			return maps.Equal(got, want), fmt.Sprintf("step %d:\n got %v\nwant %v", step, got, want)
		})
		checkLayout(t, listState(t, client))
	}
}

// Every GPU but one is full; the last holds preemptible 1g jobs. A 40 GB job that has waited
// gets room once L3 evicts some of them, and their replacements wait in the queue.
func TestE2EDefragmentEvictsForAStarvingJob(t *testing.T) {
	client := cluster(t)
	ns := namespace(t, client)
	inv, _ := newInventory(listState(t, client).Slices, driver)
	if len(inv.gpus) == 0 {
		t.Skip("no MIG devices published")
	}
	c := newE2EController(client)
	c.DefragAfter, c.Cooldown = 3*time.Second, time.Second
	c.Defrag = planner.Defrag{MaxMoves: 1, Evict: true, Costs: planner.Costs{Restart: 60}}
	start(t, c)

	ctx := context.Background()
	for i := range len(inv.gpus) - 1 {
		submit(t, client, ns, fmt.Sprintf("fill-%02d", i), 80, "pinned")
	}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "small", Namespace: ns},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To[int32](7),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "small"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "small"},
					Annotations: map[string]string{AnnMemory: "8", AnnClass: "preemptible", AnnCheckpoint: "600"}},
				Spec: podSpec(),
			},
		},
	}
	if _, err := client.AppsV1().Deployments(ns).Create(ctx, dep, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, time.Minute, func() (bool, string) {
		got := placements(listState(t, client), ns)
		return len(got) == len(inv.gpus)-1+7, fmt.Sprintf("%d of %d placed", len(got), len(inv.gpus)-1+7)
	})
	submit(t, client, ns, "big", 40, "pinned")
	waitFor(t, time.Minute, func() (bool, string) {
		got := placements(listState(t, client), ns)
		return got["big"] != "", "big not placed"
	})
	st := listState(t, client)
	checkLayout(t, st)
	gatedSmall := 0
	for _, p := range st.Pods {
		if p.Namespace == ns && p.Labels["app"] == "small" && p.DeletionTimestamp == nil && p.Spec.NodeName == "" {
			gatedSmall++
		}
	}
	if gatedSmall == 0 || gatedSmall > 4 {
		t.Errorf("%d evicted replicas waiting, want 1-4", gatedSmall)
	}
}

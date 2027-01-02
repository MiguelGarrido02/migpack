package controller

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"

	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

const driver = "gpu.nvidia.com"

var t0 = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

// h100Slice publishes a node's H100s the way gpu-sim does, including the placements it
// wrongly offers (1g@7, 2g@6, 4g@4).
func h100Slice(node string, gpus int) *resourceapi.ResourceSlice {
	shapes := []struct {
		profile string
		mem, sm int
		starts  []int
	}{
		{"1g.10gb", 1, 1, []int{0, 1, 2, 3, 4, 5, 6, 7}},
		{"1g.20gb", 2, 1, []int{0, 2, 4, 6}},
		{"2g.20gb", 2, 2, []int{0, 2, 4, 6}},
		{"3g.40gb", 4, 3, []int{0, 4}},
		{"4g.40gb", 4, 4, []int{0, 4}},
		{"7g.80gb", 8, 7, []int{0}},
	}
	s := &resourceapi.ResourceSlice{
		ObjectMeta: metav1.ObjectMeta{Name: node + "-mig"},
		Spec: resourceapi.ResourceSliceSpec{Driver: driver, NodeName: ptr.To(node),
			Pool: resourceapi.ResourcePool{Name: node, ResourceSliceCount: 1}},
	}
	for g := range gpus {
		for _, sh := range shapes {
			for _, st := range sh.starts {
				counters := map[string]resourceapi.Counter{"sm-slices": {Value: *resource.NewQuantity(int64(sh.sm), resource.DecimalSI)}}
				for i := st; i < st+sh.mem; i++ {
					counters[fmt.Sprintf("memory-slice-%d", i)] = resourceapi.Counter{Value: *resource.NewQuantity(1, resource.DecimalSI)}
				}
				s.Spec.Devices = append(s.Spec.Devices, resourceapi.Device{
					Name: fmt.Sprintf("gpu-%d-mig-%s-%d", g, strings.ReplaceAll(sh.profile, ".", ""), st),
					Attributes: map[resourceapi.QualifiedName]resourceapi.DeviceAttribute{
						"type": {StringValue: ptr.To("mig")}, "profile": {StringValue: ptr.To(sh.profile)},
					},
					ConsumesCounters: []resourceapi.DeviceCounterConsumption{{CounterSet: fmt.Sprintf("gpu-%d", g), Counters: counters}},
				})
			}
		}
	}
	return s
}

type job struct {
	name, gb, class string
	age             time.Duration
	running         bool
	device          string // allocated device, e.g. "gpu-0-mig-1g10gb-3"; empty: gated
}

func objects(node string, jobs []job) []runtime.Object {
	var objs []runtime.Object
	for i, j := range jobs {
		uid := types.UID("uid-" + j.name)
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: j.name, Namespace: "ns", UID: uid,
				CreationTimestamp: metav1.NewTime(t0.Add(-j.age).Add(time.Duration(i) * time.Millisecond)),
				Annotations:       map[string]string{AnnMemory: j.gb, AnnClass: j.class},
				OwnerReferences:   []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: j.name, UID: "job-" + uid, Controller: ptr.To(true)}}},
			Spec: corev1.PodSpec{ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: ptr.To(j.name)}}},
		}
		claim := &resourceapi.ResourceClaim{
			ObjectMeta: metav1.ObjectMeta{Name: j.name, Namespace: "ns", UID: "claim-" + uid},
			Spec: resourceapi.ResourceClaimSpec{Devices: resourceapi.DeviceClaim{Requests: []resourceapi.DeviceRequest{{
				Name: "gpu", Exactly: &resourceapi.ExactDeviceRequest{DeviceClassName: "mig.nvidia.com", AllocationMode: resourceapi.DeviceAllocationModeExactCount, Count: 1},
			}}}},
		}
		if j.device == "" {
			pod.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: Gate}}
		} else {
			claim.Status.Allocation = &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
				Results: []resourceapi.DeviceRequestAllocationResult{{Request: "gpu", Driver: driver, Pool: node, Device: j.device}}}}
			claim.Status.ReservedFor = []resourceapi.ResourceClaimConsumerReference{{Resource: "pods", Name: j.name, UID: uid}}
			pod.Spec.NodeName = node
			if j.running {
				pod.Status.Phase = corev1.PodRunning
				pod.Status.StartTime = &metav1.Time{Time: t0.Add(-j.age)}
			}
		}
		objs = append(objs, pod, claim)
	}
	return append(objs, h100Slice(node, 1), &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: node}})
}

func newController(objs ...runtime.Object) (*Controller, *fake.Clientset) {
	client := fake.NewClientset(objs...)
	return &Controller{
		Client: client, Driver: driver, DeviceClass: "mig.nvidia.com",
		Replan: planner.Replan{Policy: planner.BestFit},
		Log:    slog.New(slog.DiscardHandler),
		Now:    func() time.Time { return t0 },
	}, client
}

// current reads the cluster back, as a fresh informer cache would.
func current(t *testing.T, client *fake.Clientset) State {
	t.Helper()
	ctx := context.Background()
	pods, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	claims, _ := client.ResourceV1().ResourceClaims("").List(ctx, metav1.ListOptions{})
	rs, _ := client.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{})
	nodes, _ := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	return State{Pods: pods.Items, Claims: claims.Items, Slices: rs.Items, Nodes: nodes.Items}
}

func allocated(t *testing.T, client *fake.Clientset) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, cl := range current(t, client).Claims {
		if a := cl.Status.Allocation; a != nil {
			out[cl.Name] = a.Devices.Results[0].Device
		}
	}
	return out
}

func TestInventorySkipsPlacementsTheHardwareLacks(t *testing.T) {
	inv, warnings := newInventory([]resourceapi.ResourceSlice{*h100Slice("n1", 2)}, driver)
	if len(inv.gpus) != 2 || inv.gpus[0].model.Name != "h100" || len(inv.devices) != 2*18 {
		t.Fatalf("%d gpus, %d devices", len(inv.gpus), len(inv.devices))
	}
	if len(warnings) != 6 || !strings.Contains(strings.Join(warnings, " "), "gpu-0-mig-4g40gb-4 is not a valid 4g.40gb placement") {
		t.Errorf("%q", warnings)
	}
	d := inv.devices[deviceKey(driver, "n1", "gpu-1-mig-3g40gb-4")]
	if d == nil || d.at.GPU != 1 || d.at.Start != 4 || inv.gpus[1].model.Profiles[d.at.Profile].Name != "3g.40gb" || d.node != "n1" {
		t.Errorf("%+v", d)
	}

	// A pool being republished counts once its newest generation is complete.
	old, half := h100Slice("n1", 2), h100Slice("n1", 1)
	half.Name, half.Spec.Pool.Generation = "n1-new", 1
	if inv, _ := newInventory([]resourceapi.ResourceSlice{*old, *half}, driver); len(inv.gpus) != 1 {
		t.Errorf("%d gpus: older generation not ignored", len(inv.gpus))
	}
	half.Spec.Pool.ResourceSliceCount = 2
	if inv, w := newInventory([]resourceapi.ResourceSlice{*old, *half}, driver); len(inv.gpus) != 0 || !slices.Contains(w, "n1: 1 of 2 slices published") {
		t.Errorf("%d gpus from an incomplete pool: %q", len(inv.gpus), w)
	}

	// The planner may pick any placement of the geometry, so a GPU that lacks one is skipped.
	partial := h100Slice("n1", 2)
	partial.Spec.Devices = slices.DeleteFunc(partial.Spec.Devices, func(d resourceapi.Device) bool { return d.Name == "gpu-0-mig-7g80gb-0" })
	if inv, w := newInventory([]resourceapi.ResourceSlice{*partial}, driver); len(inv.gpus) != 1 || inv.gpus[0].id != "n1/gpu-1" ||
		!slices.Contains(w, "n1/gpu-0: publishes 17 of the 18 h100 placements") {
		t.Errorf("%+v %q", inv.gpus, w)
	}
	// Nor is one whose driver tainted a device, as when it is unhealthy.
	tainted := h100Slice("n1", 2)
	tainted.Spec.Devices[0].Taints = []resourceapi.DeviceTaint{{Key: "unhealthy", Effect: resourceapi.DeviceTaintEffectNoExecute}}
	if inv, w := newInventory([]resourceapi.ResourceSlice{*tainted}, driver); len(inv.gpus) != 1 || inv.gpus[0].id != "n1/gpu-1" ||
		!slices.Contains(w, "n1/gpu-0: gpu-0-mig-1g10gb-0 is tainted") {
		t.Errorf("%+v %q", inv.gpus, w)
	}
}

// The NVIDIA DRA driver (v0.5.1, DynamicMIG) on an H100 names devices by profile ID, counts
// multiprocessors rather than SM slices, and publishes the +me variants and the whole GPU.
func TestInventoryReadsTheNVIDIADriver(t *testing.T) {
	shapes := []struct {
		profile string
		id, mem int
		sms     int64
		starts  []int
	}{
		{"1g.10gb", 19, 1, 16, []int{0, 1, 2, 3, 4, 5, 6}},
		{"1g.10gb+me", 20, 1, 16, []int{0, 1, 2, 3, 4, 5, 6}},
		{"1g.20gb", 15, 2, 16, []int{0, 2, 4, 6}},
		{"2g.20gb", 14, 2, 32, []int{0, 2, 4}},
		{"3g.40gb", 9, 4, 60, []int{0, 4}},
		{"4g.40gb", 5, 4, 64, []int{0}},
		{"7g.80gb", 0, 8, 132, []int{0}},
	}
	s := resourceapi.ResourceSlice{ObjectMeta: metav1.ObjectMeta{Name: "n1-gpu-0"},
		Spec: resourceapi.ResourceSliceSpec{Driver: driver, NodeName: ptr.To("n1"),
			Pool: resourceapi.ResourcePool{Name: "n1", ResourceSliceCount: 1}}}
	consumes := func(start, mem int, sms int64) []resourceapi.DeviceCounterConsumption {
		c := map[string]resourceapi.Counter{"multiprocessors": {Value: *resource.NewQuantity(sms, resource.DecimalSI)}}
		for i := start; i < start+mem; i++ {
			c[fmt.Sprintf("memory-slice-%d", i)] = resourceapi.Counter{Value: *resource.NewQuantity(1, resource.DecimalSI)}
		}
		return []resourceapi.DeviceCounterConsumption{{CounterSet: "gpu-0-counter-set", Counters: c}}
	}
	for _, sh := range shapes {
		for _, st := range sh.starts {
			name := strings.NewReplacer(".", "", "+", "-").Replace(sh.profile)
			s.Spec.Devices = append(s.Spec.Devices, resourceapi.Device{
				Name: fmt.Sprintf("gpu-0-mig-%s-%d-%d", name, sh.id, st),
				Attributes: map[resourceapi.QualifiedName]resourceapi.DeviceAttribute{
					"type": {StringValue: ptr.To("mig")}, "profile": {StringValue: ptr.To(sh.profile)},
					"parentUUID": {StringValue: ptr.To("GPU-0")},
				},
				ConsumesCounters: consumes(st, sh.mem, sh.sms),
			})
		}
	}
	s.Spec.Devices = append(s.Spec.Devices, resourceapi.Device{Name: "gpu-0",
		Attributes:       map[resourceapi.QualifiedName]resourceapi.DeviceAttribute{"type": {StringValue: ptr.To("gpu")}},
		ConsumesCounters: consumes(0, 8, 132)})

	inv, warnings := newInventory([]resourceapi.ResourceSlice{s}, driver)
	if len(inv.gpus) != 1 || inv.gpus[0].model.Name != "h100" || len(inv.devices) != 18 || len(inv.others) != 8 || len(warnings) > 0 {
		t.Fatalf("%d gpus, %d devices, %d others: %q", len(inv.gpus), len(inv.devices), len(inv.others), warnings)
	}
	me := inv.others[deviceKey(driver, "n1", "gpu-0-mig-1g10gb-me-20-3")]
	if me == nil || me.at.Start != 3 || inv.gpus[0].model.Profiles[me.at.Profile].Name != "1g.10gb" {
		t.Errorf("%+v", me)
	}
}

// The whole GPU shares the MIG devices' counters: once kube-scheduler allocates it, the GPU is full.
func TestReconcileCountsTheWholeGPU(t *testing.T) {
	objs := objects("n1", []job{{name: "mig", gb: "5"}})
	counters := map[string]resourceapi.Counter{}
	for i := range 8 {
		counters[fmt.Sprintf("memory-slice-%d", i)] = resourceapi.Counter{Value: *resource.NewQuantity(1, resource.DecimalSI)}
	}
	for _, o := range objs {
		if s, ok := o.(*resourceapi.ResourceSlice); ok {
			s.Spec.Devices = append(s.Spec.Devices, resourceapi.Device{Name: "gpu-0",
				Attributes:       map[resourceapi.QualifiedName]resourceapi.DeviceAttribute{"type": {StringValue: ptr.To("gpu")}},
				ConsumesCounters: []resourceapi.DeviceCounterConsumption{{CounterSet: "gpu-0", Counters: counters}}})
		}
	}
	whole := &resourceapi.ResourceClaim{ObjectMeta: metav1.ObjectMeta{Name: "whole", Namespace: "ns", UID: "claim-whole"},
		Status: resourceapi.ResourceClaimStatus{Allocation: &resourceapi.AllocationResult{Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{Request: "gpu", Driver: driver, Pool: "n1", Device: "gpu-0"}}}}}}
	c, client := newController(append(objs, whole)...)
	if err := c.Reconcile(context.Background(), current(t, client)); err != nil {
		t.Fatal(err)
	}
	if got := allocated(t, client); got["mig"] != "" {
		t.Errorf("placed on a GPU that is allocated whole: %v", got)
	}
}

func TestReconcilePlacesExactDevicesAndUngates(t *testing.T) {
	c, client := newController(objects("n1", []job{
		{name: "a", gb: "30", device: "gpu-0-mig-3g40gb-0", running: true},
		{name: "b", gb: "8", age: 2 * time.Second},
		{name: "c", gb: "15", age: time.Second},
	})...)
	if err := c.Reconcile(context.Background(), current(t, client)); err != nil {
		t.Fatal(err)
	}
	got := allocated(t, client)
	if got["b"] != "gpu-0-mig-1g10gb-4" || got["c"] != "gpu-0-mig-1g20gb-6" {
		t.Errorf("%v", got)
	}
	st := current(t, client)
	for _, p := range st.Pods {
		if gated(p.DeepCopy()) {
			t.Errorf("%s still gated", p.Name)
		}
	}
	for _, cl := range st.Claims {
		if cl.Name == "b" && (cl.Status.ReservedFor[0].UID != "uid-b" || !slices.Contains(cl.Finalizers, resourceapi.Finalizer) ||
			cl.Status.Allocation.NodeSelector.NodeSelectorTerms[0].MatchFields[0].Values[0] != "n1") {
			t.Errorf("claim b: %+v %+v", cl.Finalizers, cl.Status)
		}
	}
}

// A cache that has not caught up must not hand the same slices to another pod.
func TestReconcileOnAStaleCacheDoesNotDoubleBook(t *testing.T) {
	objs := objects("n1", []job{{name: "a", gb: "80", age: 2 * time.Second}})
	c, client := newController(objs...)
	stale := current(t, client)
	if err := c.Reconcile(context.Background(), stale); err != nil {
		t.Fatal(err)
	}
	late := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "b", Namespace: "ns", UID: "uid-b", CreationTimestamp: metav1.NewTime(t0),
		Annotations: map[string]string{AnnMemory: "5"}},
		Spec: corev1.PodSpec{SchedulingGates: []corev1.PodSchedulingGate{{Name: Gate}}, ResourceClaims: []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimName: ptr.To("b")}}}}
	claim := objects("n1", []job{{name: "b", gb: "5"}})[1].(*resourceapi.ResourceClaim)
	for _, o := range []runtime.Object{late, claim} {
		if err := client.Tracker().Add(o); err != nil {
			t.Fatal(err)
		}
	}
	stale.Pods = append(stale.Pods, *late)
	stale.Claims = append(stale.Claims, *claim)
	if err := c.Reconcile(context.Background(), stale); err != nil {
		t.Fatal(err)
	}
	if got := allocated(t, client); got["a"] != "gpu-0-mig-7g80gb-0" || got["b"] != "" {
		t.Errorf("%v", got)
	}
}

func TestReconcileSkipsPodsItCannotPlan(t *testing.T) {
	objs := objects("n1", []job{{name: "bad", gb: "lots"}, {name: "huge", gb: "81"}, {name: "picky", gb: "5"}, {name: "ok", gb: "5"}})
	for _, o := range objs {
		if cl, ok := o.(*resourceapi.ResourceClaim); ok && cl.Name == "picky" {
			cl.Spec.Devices.Requests[0].Exactly.Selectors = []resourceapi.DeviceSelector{{CEL: &resourceapi.CELDeviceSelector{Expression: `device.attributes["gpu.nvidia.com"].profile == "7g.80gb"`}}}
		}
	}
	c, client := newController(objs...)
	if err := c.Reconcile(context.Background(), current(t, client)); err != nil {
		t.Fatal(err)
	}
	if got := allocated(t, client); len(got) != 1 || got["ok"] == "" {
		t.Errorf("%v", got)
	}
	if !strings.Contains(c.noted["ns/bad"], "not a positive number") || !strings.Contains(c.noted["ns/picky"], "selectors") {
		t.Errorf("%v", c.noted)
	}
}

// starving fills a GPU with seven 1g jobs, the last one pinned, next to a 40 GB job that has
// waited past DefragAfter.
func starving(objs ...runtime.Object) (*Controller, *fake.Clientset) {
	var jobs []job
	for i := range 7 {
		class := "preemptible"
		if i == 6 {
			class = "pinned"
		}
		jobs = append(jobs, job{name: fmt.Sprintf("s%d", i), gb: "5", class: class, running: true, age: time.Hour,
			device: fmt.Sprintf("gpu-0-mig-1g10gb-%d", i)})
	}
	big := job{name: "big", gb: "40", age: 10 * time.Minute}
	c, client := newController(append(objects("n1", append(jobs, big)), objs...)...)
	c.DefragAfter, c.Cooldown = 5*time.Minute, time.Minute
	c.Defrag = planner.Defrag{MaxMoves: 1, Evict: true, Costs: planner.Costs{Restart: 60}}
	return c, client
}

// evictions lists the pods the controller has tried to evict.
func evictions(client *fake.Clientset) []string {
	var out []string
	for _, a := range client.Actions() {
		if a.GetSubresource() == "eviction" {
			out = append(out, a.(k8stesting.CreateAction).GetObject().(interface{ GetName() string }).GetName())
		}
	}
	return out
}

// A whole-GPU job that waited gets the GPU once the preemptible jobs are evicted, and a pinned
// job is never touched.
func TestReconcileDefragmentsForAStarvingJob(t *testing.T) {
	c, client := starving()
	if err := c.Reconcile(context.Background(), current(t, client)); err != nil {
		t.Fatal(err)
	}
	evicted := evictions(client)
	slices.Sort(evicted)
	if fmt.Sprint(evicted) != "[s0 s1 s2 s3]" {
		t.Fatalf("evicted %v", evicted)
	}
	st := current(t, client)
	for _, p := range st.Pods {
		if p.Name == "big" && (p.Annotations[AnnTarget] != deviceKey(driver, "n1", "gpu-0-mig-3g40gb-0") || !gated(&p)) {
			t.Fatalf("big: %v gated=%v", p.Annotations, gated(&p))
		}
	}

	// Within the cooldown nothing more is evicted, and the target is not given away.
	n := len(client.Actions())
	if err := c.Reconcile(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	if len(client.Actions()) != n {
		t.Errorf("acted again: %v", client.Actions()[n:])
	}

	// The evicted pods go; their claims are released and big gets exactly its target.
	for _, name := range evicted {
		_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "ns", name)
		_ = client.Tracker().Delete(resourceapi.SchemeGroupVersion.WithResource("resourceclaims"), "ns", name)
	}
	if err := c.Reconcile(context.Background(), current(t, client)); err != nil {
		t.Fatal(err)
	}
	if got := allocated(t, client); got["big"] != "gpu-0-mig-3g40gb-0" {
		t.Errorf("%v", got)
	}
	for _, p := range current(t, client).Pods {
		if p.Name == "big" && (gated(&p) || p.Annotations[AnnTarget] != "") {
			t.Errorf("big not released: %v", p.Annotations)
		}
	}
}

// kube-scheduler undoes an allocation on a node the pod cannot run on, so migpack must not
// make one: n1 is tainted and n2 is not, and the pods say which they accept.
// A pod that another gate still holds, such as one Kueue has not admitted, is left alone.
func TestReconcileWaitsForOtherGates(t *testing.T) {
	objs := objects("n1", []job{{name: "held", gb: "80", age: time.Second}, {name: "free", gb: "5"}})
	held := objs[0].(*corev1.Pod)
	held.Spec.SchedulingGates = append([]corev1.PodSchedulingGate{{Name: "kueue.x-k8s.io/admission"}}, held.Spec.SchedulingGates...)
	c, client := newController(objs...)
	if err := c.Reconcile(context.Background(), current(t, client)); err != nil {
		t.Fatal(err)
	}
	if got := allocated(t, client); got["held"] != "" || got["free"] == "" {
		t.Fatalf("%v", got)
	}
	p, _ := client.CoreV1().Pods("ns").Get(context.Background(), "held", metav1.GetOptions{})
	if len(p.Spec.SchedulingGates) != 2 {
		t.Fatalf("gates: %v", p.Spec.SchedulingGates)
	}
}

func TestReconcileOnlyUsesNodesThePodAccepts(t *testing.T) {
	objs := objects("n1", []job{{name: "plain", gb: "80"}, {name: "tolerant", gb: "80"}, {name: "picky", gb: "80"}})
	objs = append(objs, h100Slice("n2", 1), &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n2", Labels: map[string]string{"zone": "b"}}})
	for _, o := range objs {
		switch o := o.(type) {
		case *corev1.Node:
			if o.Name == "n1" {
				o.Spec.Taints = []corev1.Taint{{Key: "gpu", Effect: corev1.TaintEffectNoSchedule}}
			}
		case *corev1.Pod:
			switch o.Name {
			case "tolerant":
				o.Spec.Tolerations = []corev1.Toleration{{Key: "gpu", Operator: corev1.TolerationOpExists}}
			case "picky":
				o.Spec.NodeSelector = map[string]string{"zone": "c"}
			}
		}
	}
	c, client := newController(objs...)
	if err := c.Reconcile(context.Background(), current(t, client)); err != nil {
		t.Fatal(err)
	}
	got := allocated(t, client)
	claims := map[string]string{}
	for _, cl := range current(t, client).Claims {
		if a := cl.Status.Allocation; a != nil {
			claims[cl.Name] = a.Devices.Results[0].Pool
		}
	}
	if claims["plain"] != "n2" || claims["tolerant"] != "n1" || got["picky"] != "" {
		t.Errorf("%v", claims)
	}
	if !strings.Contains(c.noted["ns/picky"], "no node") {
		t.Errorf("%v", c.noted)
	}
}

// Nothing would recreate a pod without an owner, so L3 never evicts one.
func TestReconcileDefragmentKeepsPodsWithoutOwners(t *testing.T) {
	c, client := starving()
	for _, p := range current(t, client).Pods {
		p.OwnerReferences = nil
		if err := client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), &p, "ns"); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Reconcile(context.Background(), current(t, client)); err != nil {
		t.Fatal(err)
	}
	if e := evictions(client); len(e) > 0 {
		t.Errorf("evicted %v", e)
	}
}

// When a disruption budget blocks the evictions, the target is not promised for ever: after the
// cooldown the pod queues again, and the jobs that did not move may be tried again.
func TestReconcileDropsATargetThatStaysHeld(t *testing.T) {
	c, client := starving()
	blocked := true
	client.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() == "eviction" && blocked {
			return true, nil, apierrors.NewTooManyRequests("the disruption budget allows none", 0)
		}
		return false, nil, nil
	})
	ctx := context.Background()
	if err := c.Reconcile(ctx, current(t, client)); err == nil {
		t.Fatal("blocked evictions not reported")
	}
	c.Now = func() time.Time { return t0.Add(time.Minute) }
	if err := c.Reconcile(ctx, current(t, client)); err != nil {
		t.Fatal(err)
	}
	for _, p := range current(t, client).Pods {
		if p.Name == "big" && p.Annotations[AnnTarget] != "" {
			t.Fatalf("target kept: %v", p.Annotations)
		}
	}
	blocked = false
	n := len(evictions(client))
	if err := c.Reconcile(ctx, current(t, client)); err != nil {
		t.Fatal(err)
	}
	if e := evictions(client)[n:]; len(e) != 4 {
		t.Errorf("evicted %v on the retry", e)
	}
}

// kube-scheduler deallocates a claim when the pod cannot run on the chosen node; migpack places
// the pod again, elsewhere.
func TestReconcileTakesBackPodsTheSchedulerRefused(t *testing.T) {
	objs := append(objects("n1", []job{{name: "a", gb: "80"}}), h100Slice("n2", 1), &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n2"}})
	c, client := newController(objs...)
	ctx := context.Background()
	pools := map[string]bool{}
	for round := range 3 {
		if err := c.Reconcile(ctx, current(t, client)); err != nil {
			t.Fatal(err)
		}
		cl, _ := client.ResourceV1().ResourceClaims("ns").Get(ctx, "a", metav1.GetOptions{})
		if cl.Status.Allocation == nil {
			t.Fatalf("round %d: not placed", round)
		}
		pools[cl.Status.Allocation.Devices.Results[0].Pool] = true
		cl.Status.Allocation, cl.Status.ReservedFor, cl.ResourceVersion = nil, nil, fmt.Sprint(round+1)
		if err := client.Tracker().Update(resourceapi.SchemeGroupVersion.WithResource("resourceclaims"), cl, "ns"); err != nil {
			t.Fatal(err)
		}
	}
	if len(pools) != 2 {
		t.Errorf("placed on %v, want both nodes", pools)
	}
}

// A job L3 moves out of the way gets, once recreated, the destination the plan chose for it,
// even when an older request could use it.
func TestReconcileKeepsDestinationsForReplacements(t *testing.T) {
	jobs := []job{{name: "q0", gb: "5", running: true, device: "gpu-1-mig-1g10gb-0"}, {name: "q4", gb: "5", running: true, device: "gpu-1-mig-1g10gb-4"}}
	for i := range 7 {
		class := "preemptible"
		if i > 3 {
			class = "pinned"
		}
		jobs = append(jobs, job{name: fmt.Sprintf("s%d", i), gb: "5", class: class, running: true, age: time.Hour, device: fmt.Sprintf("gpu-0-mig-1g10gb-%d", i)})
	}
	jobs = append(jobs, job{name: "big", gb: "40", age: 10 * time.Minute})
	objs := objects("n1", jobs)
	objs[len(objs)-2] = h100Slice("n1", 2)
	c, client := newController(objs...)
	c.DefragAfter, c.Cooldown = 5*time.Minute, time.Minute
	c.Defrag = planner.Defrag{MaxMoves: 2, Costs: planner.Costs{Restart: 60}}
	ctx := context.Background()
	if err := c.Reconcile(ctx, current(t, client)); err != nil {
		t.Fatal(err)
	}
	if ev := evictions(client); len(ev) != 4 {
		t.Fatalf("evicted %v", ev)
	}
	var kept []string
	for _, ks := range c.kept {
		for _, k := range ks {
			kept = append(kept, k.device)
		}
	}
	want := c.kept["job-uid-s0"][0].device

	// s0 is recreated; an older 5 GB request must not take what is kept for the others.
	fresh := objects("n1", []job{{name: "x", gb: "5", age: time.Minute}, {name: "s0-new", gb: "5", class: "preemptible"}})
	fresh[2].(*corev1.Pod).OwnerReferences = current(t, client).Pods[slices.IndexFunc(current(t, client).Pods, func(p corev1.Pod) bool { return p.Name == "s0" })].OwnerReferences
	_ = client.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "ns", "s0")
	_ = client.Tracker().Delete(resourceapi.SchemeGroupVersion.WithResource("resourceclaims"), "ns", "s0")
	for _, o := range fresh[:4] {
		if err := client.Tracker().Add(o); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Reconcile(ctx, current(t, client)); err != nil {
		t.Fatal(err)
	}
	got := allocated(t, client)
	if deviceKey(driver, "n1", got["s0-new"]) != want {
		t.Errorf("s0-new got %s, want %s", got["s0-new"], want)
	}
	if got["x"] == "" || slices.Contains(kept, deviceKey(driver, "n1", got["x"])) {
		t.Errorf("x got %q, kept %v", got["x"], kept)
	}
	p, _ := client.CoreV1().Pods("ns").Get(ctx, "s0-new", metav1.GetOptions{})
	if p.Annotations[AnnMoves] != "1" {
		t.Errorf("moves: %v", p.Annotations)
	}
}

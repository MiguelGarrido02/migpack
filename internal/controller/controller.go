package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	corev1helpers "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"
	"k8s.io/utils/ptr"

	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

// The scheduling gate and pod annotations through which migpack manages a pod.
const (
	Gate          = "migpack.io/placement"
	AnnMemory     = "migpack.io/memory"     // GB the job needs
	AnnMinSM      = "migpack.io/min-sm"     // compute slices it needs at least
	AnnClass      = "migpack.io/class"      // pinned, preemptible or migratable
	AnnCheckpoint = "migpack.io/checkpoint" // seconds between the job's checkpoints
	AnnTarget     = "migpack.io/target"     // device promised to the pod while L3 makes room
	AnnMoves      = "migpack.io/moves"      // times L3 has moved the job
)

// keepFor is how long L3 keeps an evicted pod's destination for its replacement.
const keepFor = 2 * time.Minute

type Controller struct {
	Client      kubernetes.Interface
	Driver      string // e.g. gpu.nvidia.com
	DeviceClass string // the class of the claims migpack allocates, e.g. mig.nvidia.com
	Replan      planner.Replan
	Defrag      planner.Defrag
	DefragAfter time.Duration // 0 disables L3
	Cooldown    time.Duration
	Log         *slog.Logger
	Now         func() time.Time

	assumed    map[types.UID]assumption      // claims allocated here that the cache does not show yet
	promised   map[types.UID]string          // targets set here that the cache does not show yet
	kept       map[types.UID][]keep          // by owner: destinations L3 keeps for the pods it evicted
	placedOn   map[types.UID]string          // by pod: node of the last allocation made here
	avoid      map[types.UID]map[string]bool // by pod: nodes kube-scheduler refused it on
	lastDefrag time.Time
	noted      map[string]string
	touched    map[string]bool
}

type keep struct {
	device string
	until  time.Time
	moves  int
}

type assumption struct {
	device string
	pod    types.UID
	stale  []string // the claim's resource versions before the allocation was written
}

// State is what the controller sees of the cluster at one moment.
type State struct {
	Slices  []resourceapi.ResourceSlice
	Claims  []resourceapi.ResourceClaim
	Pods    []corev1.Pod
	Nodes   []corev1.Node
	Classes []resourceapi.DeviceClass
}

// queued is a gated pod and the claim migpack allocates for it.
type queued struct {
	pod   *corev1.Pod
	claim *resourceapi.ResourceClaim
	req   planner.Request
	moves int
}

func (c *Controller) init() {
	if c.assumed == nil {
		c.assumed, c.promised, c.kept, c.noted = map[types.UID]assumption{}, map[types.UID]string{}, map[types.UID][]keep{}, map[string]string{}
		c.placedOn, c.avoid = map[types.UID]string{}, map[types.UID]map[string]bool{}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
}

// Reconcile plans every gated pod against the cluster and applies the result.
func (c *Controller) Reconcile(ctx context.Context, st State) error {
	c.init()
	c.touched = map[string]bool{}
	defer c.forget()
	now := c.Now()
	inv, warnings := newInventory(st.Slices, c.Driver)
	if slices.Sort(warnings); len(warnings) > 0 {
		c.note("inventory", fmt.Sprintf("skipping %d published devices, GPUs or pools, such as %s", len(warnings), warnings[0]))
	}
	slices.SortFunc(st.Claims, func(a, b resourceapi.ResourceClaim) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	claims := map[string]*resourceapi.ResourceClaim{}
	for i := range st.Claims {
		cl := &st.Claims[i]
		claims[cl.Namespace+"/"+cl.Name] = cl
	}
	cluster, owners := c.snapshot(inv, st, now)

	var errs []error
	var waiting []queued
	for i := range st.Pods {
		pod := &st.Pods[i]
		if !managed(pod) {
			continue
		}
		q, err := c.queued(pod, claims, now)
		if err == nil {
			q.req.Only, err = eligible(pod, inv, st.Nodes)
		}
		if err != nil {
			c.note(key(pod), err.Error())
			continue
		}
		if q.claim == nil {
			continue // its claim is not created yet
		}
		if q.claim.Status.Allocation != nil || c.assumed[q.claim.UID].device != "" {
			if gated(pod) {
				errs = append(errs, c.ungate(ctx, pod, 0))
			}
			continue
		}
		if n := c.placedOn[pod.UID]; n != "" && !gated(pod) {
			// kube-scheduler undid the allocation, as it does when the pod cannot run on that node.
			if c.avoid[pod.UID] == nil {
				c.avoid[pod.UID] = map[string]bool{}
			}
			c.avoid[pod.UID][n] = true
			delete(c.placedOn, pod.UID)
		}
		q.req.Only = c.avoiding(pod.UID, inv, q.req.Only)
		waiting = append(waiting, q)
	}
	slices.SortStableFunc(waiting, func(a, b queued) int {
		return cmp.Or(a.pod.CreationTimestamp.Compare(b.pod.CreationTimestamp.Time), cmp.Compare(key(a.pod), key(b.pod)))
	})

	var queue []queued
	for _, q := range waiting {
		t := c.target(q.pod)
		if t == "" {
			if d, moves := c.keptFor(q, inv, cluster); d != nil {
				q.moves = moves
				errs = append(errs, c.allocate(ctx, cluster, q, d, st.Classes))
				continue
			}
		}
		d := inv.devices[t]
		switch {
		case t == "":
			queue = append(queue, q)
		case d == nil:
			c.note(key(q.pod), "target "+t+" is gone; queueing again")
			queue = append(queue, q)
		case !q.req.Only[d.at.GPU]:
			c.note(key(q.pod), "target "+t+" is on a node the pod can no longer run on; queueing again")
			queue = append(queue, q)
		case inv.gpus[d.at.GPU].model.Fits(cluster[d.at.GPU].State, d.at.Profile, d.at.Start):
			errs = append(errs, c.allocate(ctx, cluster, q, d, st.Classes))
		case now.Sub(c.lastDefrag) >= c.Cooldown && held(cluster[d.at.GPU], owners[d.at.GPU], inv.mask(d)):
			c.note(key(q.pod), "target "+t+" is still held by a pod that is not leaving; dropping it")
			errs = append(errs, c.drop(ctx, q.pod))
		}
	}

	reqs := make([]planner.Request, len(queue))
	for i, q := range queue {
		reqs[i] = q.req
	}
	placed := map[int]bool{}
	for _, a := range c.Replan.Plan(cluster, reqs) {
		placed[a.Request] = true
		errs = append(errs, c.allocate(ctx, cluster, queue[a.Request], inv.at[a.Placement], st.Classes))
	}

	if c.DefragAfter > 0 && now.Sub(c.lastDefrag) >= c.Cooldown {
		for i, q := range queue {
			if placed[i] || q.req.Waiting < c.DefragAfter.Seconds() {
				continue
			}
			plan, ok := c.Defrag.Plan(cluster, q.req)
			if !ok {
				break
			}
			errs = append(errs, c.defrag(ctx, inv, q.pod, owners, plan))
			break
		}
	}
	return errors.Join(slices.DeleteFunc(errs, benign)...)
}

// benign errors come from a stale cache; the next round sees the change and moves on.
func benign(err error) bool {
	return err == nil || apierrors.IsConflict(err) || apierrors.IsNotFound(err)
}

// note logs a problem with a subject once, for as long as each round notes it again.
func (c *Controller) note(subject, problem string) {
	c.touched[subject] = true
	if c.noted[subject] != problem {
		c.noted[subject] = problem
		c.Log.Warn(problem, "subject", subject)
	}
}

// forget drops the problems this round did not note again.
func (c *Controller) forget() {
	for s := range c.noted {
		if !c.touched[s] {
			delete(c.noted, s)
		}
	}
}

// managed tells whether migpack places the pod: it is not bound or going, and no gate but
// migpack's holds it. An ungated one is a pod whose allocation kube-scheduler undid.
func managed(pod *corev1.Pod) bool {
	gates := pod.Spec.SchedulingGates
	return (pod.Annotations[AnnMemory] != "" || gated(pod)) && pod.DeletionTimestamp == nil && pod.Spec.NodeName == "" &&
		(pod.Status.Phase == corev1.PodPending || pod.Status.Phase == "") &&
		(len(gates) == 0 || len(gates) == 1 && gates[0].Name == Gate)
}

// avoiding takes out the nodes kube-scheduler refused the pod on, unless that leaves none.
func (c *Controller) avoiding(uid types.UID, inv *inventory, only []bool) []bool {
	if len(c.avoid[uid]) == 0 {
		return only
	}
	out := slices.Clone(only)
	for g := range out {
		out[g] = out[g] && !c.avoid[uid][inv.gpus[g].node]
	}
	if !slices.Contains(out, true) {
		delete(c.avoid, uid)
		return only
	}
	return out
}

// keptFor takes a destination L3 kept for a pod of the same owner that it evicted.
func (c *Controller) keptFor(q queued, inv *inventory, cluster planner.Cluster) (*device, int) {
	o := owner(q.pod)
	for i, k := range c.kept[o] {
		d := inv.devices[k.device]
		if d == nil || !q.req.Only[d.at.GPU] {
			continue
		}
		m := inv.gpus[d.at.GPU].model
		if pr := m.Profiles[d.at.Profile]; pr.MemoryGB < q.req.MemoryGB || pr.SMSlices < q.req.MinSM || !m.Fits(cluster[d.at.GPU].State, d.at.Profile, d.at.Start) {
			continue
		}
		c.kept[o] = slices.Delete(c.kept[o], i, i+1)
		return d, k.moves
	}
	return nil, 0
}

// target is the device promised to a pod by L3, if any.
func (c *Controller) target(pod *corev1.Pod) string {
	if t := pod.Annotations[AnnTarget]; t != "" {
		return t
	}
	return c.promised[pod.UID]
}

// snapshot builds the planner's view from the allocated claims; owners[g][i] is the pod of
// cluster[g].Instances[i], if it is still there.
func (c *Controller) snapshot(inv *inventory, st State, now time.Time) (planner.Cluster, [][]*corev1.Pod) {
	cluster := make(planner.Cluster, len(inv.gpus))
	owners := make([][]*corev1.Pod, len(inv.gpus))
	for i, g := range inv.gpus {
		cluster[i].Model = g.model
	}
	pods := map[types.UID]*corev1.Pod{}
	for i := range st.Pods {
		pods[st.Pods[i].UID] = &st.Pods[i]
	}
	seen := map[types.UID]bool{}
	for _, cl := range st.Claims {
		seen[cl.UID] = true
		var results []string
		var consumer types.UID
		if a := cl.Status.Allocation; a != nil {
			delete(c.assumed, cl.UID)
			for _, r := range a.Devices.Results {
				results = append(results, deviceKey(r.Driver, r.Pool, r.Device))
			}
			for _, r := range cl.Status.ReservedFor {
				if r.Resource == "pods" {
					consumer = r.UID
				}
			}
		} else if a, ok := c.assumed[cl.UID]; ok && slices.Contains(a.stale, cl.ResourceVersion) {
			results, consumer = []string{a.device}, a.pod
		} else {
			delete(c.assumed, cl.UID) // undone since, as kube-scheduler does when the pod cannot run there
		}
		for _, k := range results {
			d := cmp.Or(inv.devices[k], inv.others[k])
			if d == nil {
				continue
			}
			g := &cluster[d.at.GPU]
			pr := g.Model.Profiles[d.at.Profile]
			if !g.Model.Fits(g.State, d.at.Profile, d.at.Start) {
				c.note("claim "+cl.Namespace+"/"+cl.Name, "device "+k+" overlaps another allocation")
				continue
			}
			g.State = g.State.With(pr, d.at.Start)
			in := planner.Instance{Profile: d.at.Profile, Start: d.at.Start, Job: cl.Namespace + "/" + cl.Name, MemoryGB: pr.MemoryGB, Busy: true}
			pod := pods[consumer]
			if pod != nil {
				in.Job = key(pod)
				if r, err := request(pod); err == nil {
					in.Class, in.MemoryGB = r.Class, r.MemoryGB
				}
				in.Busy = pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil
				if metav1.GetControllerOf(pod) == nil {
					in.Class = planner.Pinned // nothing would recreate it
				}
				in.Moves = moves(pod)
				in.Lost = lost(pod, now)
			}
			g.Instances = append(g.Instances, in)
			owners[d.at.GPU] = append(owners[d.at.GPU], pod)
		}
	}
	for uid := range c.assumed {
		if !seen[uid] {
			delete(c.assumed, uid)
		}
	}
	live := map[types.UID]bool{}
	for i := range st.Pods {
		p := &st.Pods[i]
		if !gated(p) || p.DeletionTimestamp != nil {
			continue
		}
		live[p.UID] = true
		if p.Annotations[AnnTarget] != "" {
			delete(c.promised, p.UID)
		}
		if d := inv.devices[c.target(p)]; d != nil {
			cluster[d.at.GPU].Reserved |= inv.mask(d)
		}
	}
	for uid := range c.promised {
		if !live[uid] {
			delete(c.promised, uid)
		}
	}
	for o, ks := range c.kept {
		if ks = slices.DeleteFunc(ks, func(k keep) bool { return now.After(k.until) }); len(ks) == 0 {
			delete(c.kept, o)
			continue
		}
		c.kept[o] = ks
		for _, k := range ks {
			if d := inv.devices[k.device]; d != nil {
				cluster[d.at.GPU].Reserved |= inv.mask(d)
			}
		}
	}
	for uid := range c.placedOn {
		if pods[uid] == nil {
			delete(c.placedOn, uid)
			delete(c.avoid, uid)
		}
	}
	return cluster, owners
}

// queued finds the pod's MIG claim; a nil claim means it is not created yet.
func (c *Controller) queued(pod *corev1.Pod, claims map[string]*resourceapi.ResourceClaim, now time.Time) (queued, error) {
	req, err := request(pod)
	if err != nil {
		return queued{}, err
	}
	req.ID = key(pod)
	req.Waiting = now.Sub(pod.CreationTimestamp.Time).Seconds()
	q := queued{pod: pod, req: req}
	missing := false
	for _, pc := range pod.Spec.ResourceClaims {
		name := ptr.Deref(pc.ResourceClaimName, "")
		for _, s := range pod.Status.ResourceClaimStatuses {
			if s.Name == pc.Name {
				name = ptr.Deref(s.ResourceClaimName, "")
			}
		}
		cl := claims[pod.Namespace+"/"+name]
		if cl == nil {
			missing = true
			continue
		}
		rs := cl.Spec.Devices.Requests
		if len(rs) != 1 || rs[0].Exactly == nil || rs[0].Exactly.DeviceClassName != c.DeviceClass {
			continue
		}
		if e := rs[0].Exactly; e.AllocationMode == resourceapi.DeviceAllocationModeAll || e.Count > 1 {
			return q, fmt.Errorf("claim %s asks for more than one device", cl.Name)
		}
		if len(rs[0].Exactly.Selectors) > 0 {
			return q, fmt.Errorf("claim %s has selectors, which migpack does not evaluate", cl.Name)
		}
		if q.claim != nil {
			return q, errors.New("more than one MIG claim")
		}
		q.claim = cl
	}
	if q.claim == nil && !missing {
		return q, fmt.Errorf("no claim of class %s", c.DeviceClass)
	}
	return q, nil
}

// allocate gives a pod's claim one exact device, as kube-scheduler would, then lifts the gate.
func (c *Controller) allocate(ctx context.Context, cluster planner.Cluster, q queued, d *device, classes []resourceapi.DeviceClass) error {
	g := &cluster[d.at.GPU]
	g.State = g.State.With(g.Model.Profiles[d.at.Profile], d.at.Start)
	g.Reserved &^= g.Model.Profiles[d.at.Profile].Mask(d.at.Start)
	g.Instances = append(g.Instances, planner.Instance{Profile: d.at.Profile, Start: d.at.Start, Job: q.req.ID, Class: q.req.Class, MemoryGB: q.req.MemoryGB, Busy: true})

	claims := c.Client.ResourceV1().ResourceClaims(q.claim.Namespace)
	cl := q.claim.DeepCopy()
	stale := []string{cl.ResourceVersion}
	if !slices.Contains(cl.Finalizers, resourceapi.Finalizer) {
		cl.Finalizers = append(cl.Finalizers, resourceapi.Finalizer)
		var err error
		if cl, err = claims.Update(ctx, cl, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("claim %s: %w", q.claim.Name, err)
		}
	}
	req := cl.Spec.Devices.Requests[0]
	cl.Status.Allocation = &resourceapi.AllocationResult{
		Devices: resourceapi.DeviceAllocationResult{
			Results: []resourceapi.DeviceRequestAllocationResult{{Request: req.Name, Driver: d.driver, Pool: d.pool, Device: d.name}},
			Config:  configs(cl, req.Exactly.DeviceClassName, classes),
		},
		NodeSelector: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{d.node}}},
		}}},
	}
	cl.Status.ReservedFor = []resourceapi.ResourceClaimConsumerReference{{Resource: "pods", Name: q.pod.Name, UID: q.pod.UID}}
	stale = append(stale, cl.ResourceVersion)
	if _, err := claims.UpdateStatus(ctx, cl, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("claim %s: %w", q.claim.Name, err)
	}
	c.assumed[cl.UID] = assumption{d.key(), q.pod.UID, stale}
	c.placedOn[q.pod.UID] = d.node
	c.Log.Info("placed", "pod", q.req.ID, "device", d.key(), "node", d.node)
	return c.ungate(ctx, q.pod, q.moves)
}

// configs carries the class's and the claim's opaque driver configuration into the
// allocation, as kube-scheduler does.
func configs(cl *resourceapi.ResourceClaim, class string, classes []resourceapi.DeviceClass) []resourceapi.DeviceAllocationConfiguration {
	var out []resourceapi.DeviceAllocationConfiguration
	for _, dc := range classes {
		if dc.Name == class {
			for _, cfg := range dc.Spec.Config {
				out = append(out, resourceapi.DeviceAllocationConfiguration{Source: resourceapi.AllocationConfigSourceClass,
					Requests: []string{cl.Spec.Devices.Requests[0].Name}, DeviceConfiguration: cfg.DeviceConfiguration})
			}
		}
	}
	for _, cfg := range cl.Spec.Devices.Config {
		out = append(out, resourceapi.DeviceAllocationConfiguration{Source: resourceapi.AllocationConfigSourceClaim, Requests: cfg.Requests, DeviceConfiguration: cfg.DeviceConfiguration})
	}
	return out
}

// ungate lifts migpack's gate and target, and records the moves L3 made to the job.
func (c *Controller) ungate(ctx context.Context, pod *corev1.Pod, moves int) error {
	if !gated(pod) && pod.Annotations[AnnTarget] == "" && moves == 0 {
		return nil
	}
	p := pod.DeepCopy()
	p.Spec.SchedulingGates = slices.DeleteFunc(p.Spec.SchedulingGates, func(g corev1.PodSchedulingGate) bool { return g.Name == Gate })
	delete(p.Annotations, AnnTarget)
	if moves > 0 {
		if p.Annotations == nil {
			p.Annotations = map[string]string{}
		}
		p.Annotations[AnnMoves] = strconv.Itoa(moves)
	}
	if _, err := c.Client.CoreV1().Pods(p.Namespace).Update(ctx, p, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("pod %s: %w", key(pod), err)
	}
	return nil
}

// defrag promises the plan's target to the pod, then evicts the jobs in the way. Their owners
// recreate them, and each replacement gets the destination the plan chose, kept for it.
func (c *Controller) defrag(ctx context.Context, inv *inventory, pod *corev1.Pod, owners [][]*corev1.Pod, plan planner.MovePlan) error {
	var victims []*corev1.Pod
	for _, mv := range plan.Moves {
		v := owners[mv.GPU][mv.Instance]
		if v == nil {
			return fmt.Errorf("L3 plan moves an instance with no pod on GPU %s", inv.gpus[mv.GPU].id)
		}
		victims = append(victims, v)
	}
	p := pod.DeepCopy()
	if p.Annotations == nil {
		p.Annotations = map[string]string{}
	}
	p.Annotations[AnnTarget] = inv.at[plan.Target].key()
	if _, err := c.Client.CoreV1().Pods(p.Namespace).Update(ctx, p, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("pod %s: %w", key(pod), err)
	}
	c.promised[pod.UID] = p.Annotations[AnnTarget]
	c.lastDefrag = c.Now()
	c.Log.Info("making room", "pod", key(pod), "target", p.Annotations[AnnTarget], "moves", len(victims), "cost", plan.Cost)
	var errs []error
	for i, v := range victims {
		uid := v.UID
		err := c.Client.CoreV1().Pods(v.Namespace).EvictV1(ctx, &policyv1.Eviction{
			ObjectMeta:    metav1.ObjectMeta{Name: v.Name, Namespace: v.Namespace},
			DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}},
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("evict %s: %w", key(v), err))
			continue
		}
		if to := plan.Moves[i].To; to != nil && inv.at[*to] != nil {
			c.kept[owner(v)] = append(c.kept[owner(v)], keep{inv.at[*to].key(), c.Now().Add(keepFor), moves(v) + 1})
		}
	}
	return errors.Join(errs...)
}

// held tells whether a pod that is not on its way out still uses any of the memory slices in
// mask, as when a disruption budget blocked an eviction or another allocator took the slices.
func held(g planner.GPU, owners []*corev1.Pod, mask uint8) bool {
	for i, p := range owners {
		in := g.Instances[i]
		leaving := p == nil || p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
		if !leaving && g.Model.Profiles[in.Profile].Mask(in.Start)&mask != 0 {
			return true
		}
	}
	return false
}

// drop withdraws the pod's target, so that it queues again.
func (c *Controller) drop(ctx context.Context, pod *corev1.Pod) error {
	delete(c.promised, pod.UID)
	p := pod.DeepCopy()
	delete(p.Annotations, AnnTarget)
	if _, err := c.Client.CoreV1().Pods(p.Namespace).Update(ctx, p, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("pod %s: %w", key(pod), err)
	}
	return nil
}

// eligible marks the GPUs on nodes the pod could be scheduled to, by its node selector,
// required node affinity and tolerations; kube-scheduler would undo an allocation elsewhere.
func eligible(pod *corev1.Pod, inv *inventory, nodes []corev1.Node) ([]bool, error) {
	fits := map[string]bool{}
	affinity := nodeaffinity.GetRequiredNodeAffinity(pod)
	for i := range nodes {
		n := &nodes[i]
		taints := n.Spec.Taints
		if n.Spec.Unschedulable {
			taints = append(slices.Clip(taints), corev1.Taint{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule})
		}
		_, untolerated := corev1helpers.FindMatchingUntoleratedTaint(klog.Background(), taints, pod.Spec.Tolerations, func(t *corev1.Taint) bool {
			return t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute
		}, false)
		ok, _ := affinity.Match(n)
		fits[n.Name] = ok && !untolerated && n.DeletionTimestamp == nil
	}
	only := make([]bool, len(inv.gpus))
	any := false
	for g, gpu := range inv.gpus {
		only[g] = fits[gpu.node]
		any = any || only[g]
	}
	if !any {
		return nil, errors.New("no node with MIG devices accepts the pod (node selector, affinity or taints)")
	}
	return only, nil
}

func request(pod *corev1.Pod) (planner.Request, error) {
	a := pod.Annotations
	var r planner.Request
	gb, err := strconv.ParseFloat(a[AnnMemory], 64)
	if err != nil || !(gb > 0) || math.IsInf(gb, 0) {
		return r, fmt.Errorf("annotation %s=%q is not a positive number of GB", AnnMemory, a[AnnMemory])
	}
	r.MemoryGB = gb
	if s := a[AnnMinSM]; s != "" {
		if r.MinSM, err = strconv.Atoi(s); err != nil || r.MinSM < 0 {
			return r, fmt.Errorf("annotation %s=%q is not a count of slices", AnnMinSM, s)
		}
	}
	if r.Class, err = planner.ParseClass(a[AnnClass]); err != nil {
		return r, err
	}
	return r, nil
}

// lost estimates the work an eviction throws away: all of it since the last checkpoint.
func moves(pod *corev1.Pod) int {
	n, _ := strconv.Atoi(pod.Annotations[AnnMoves])
	return n
}

func lost(pod *corev1.Pod, now time.Time) float64 {
	if pod.Status.StartTime == nil {
		return 0
	}
	ran := max(0, now.Sub(pod.Status.StartTime.Time).Seconds())
	every, err := strconv.ParseFloat(pod.Annotations[AnnCheckpoint], 64)
	if err != nil || !(every > 0) {
		return ran
	}
	return math.Mod(ran, every)
}

func gated(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Spec.SchedulingGates, func(g corev1.PodSchedulingGate) bool { return g.Name == Gate })
}

func owner(pod *corev1.Pod) types.UID {
	if ref := metav1.GetControllerOf(pod); ref != nil {
		return ref.UID
	}
	return pod.UID
}

func key(pod *corev1.Pod) string { return pod.Namespace + "/" + pod.Name }

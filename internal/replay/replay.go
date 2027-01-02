// Package replay runs a trace on a cluster, for comparing migpack with its simulator.
package replay

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"

	"github.com/MiguelGarrido02/migpack/internal/controller"
	"github.com/MiguelGarrido02/migpack/internal/trace"
	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

// Config runs a trace on a cluster. Each job becomes a pod, created at its arrival and deleted
// once it has run for its duration, with time compressed by Speedup. A pod L3 evicts is
// recreated with the work it has left, as its owner would; each job's owner is a ConfigMap.
type Config struct {
	Client      kubernetes.Interface
	Namespace   string
	DeviceClass string
	Image       string
	Speedup     float64
	Tolerations []corev1.Toleration
	Poll        time.Duration
}

// Outcome is one job's life on the cluster, in trace seconds since the replay began.
type Outcome struct {
	ID       string  `json:"id"`
	MemoryGB float64 `json:"memoryGB"`
	Class    string  `json:"class"`
	Arrival  float64 `json:"arrival"`
	Started  float64 `json:"started"` // first seen running
	Finished float64 `json:"finished"`
	Wait     float64 `json:"wait"` // queued until running, over all its runs
	Restarts int     `json:"restarts"`
	Device   string  `json:"device"` // of its last run
}

const replayLabel = "migpack.io/replay"

type run struct {
	job      trace.Job
	index    int
	owner    metav1.OwnerReference
	pod      string
	attempt  int
	left     float64   // trace seconds of work
	queuedAt float64   // trace time the current pod was created
	since    time.Time // when the current pod was first seen running
	deleting bool
	out      Outcome
}

// Run replays jobs, sorted by arrival, and reports each when it finishes. It removes what it
// created when it returns.
func (r Config) Run(ctx context.Context, jobs []trace.Job, emit func(Outcome)) error {
	if !(r.Speedup > 0) || math.IsInf(r.Speedup, 0) {
		return errors.New("speedup must be a positive number")
	}
	tmpl, err := controller.EnsureTemplate(ctx, r.Client, r.Namespace, r.DeviceClass)
	if err != nil {
		return err
	}
	defer r.cleanup()
	start := time.Now()
	at := func(t time.Time) float64 { return t.Sub(start).Seconds() * r.Speedup }
	runs := make([]*run, len(jobs))
	next, done := 0, 0
	for done < len(jobs) {
		now := time.Now()
		for ; next < len(jobs) && jobs[next].Arrival <= at(now); next++ {
			rn := &run{job: jobs[next], index: next, left: jobs[next].Duration}
			rn.out = Outcome{ID: rn.job.ID, MemoryGB: rn.job.MemoryGB, Class: rn.job.Class.String(), Arrival: rn.job.Arrival}
			cm, err := r.Client.CoreV1().ConfigMaps(r.Namespace).Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
				Name: fmt.Sprintf("replay-%05d", next), Labels: map[string]string{replayLabel: "true"}}}, metav1.CreateOptions{})
			if err != nil {
				return err
			}
			rn.owner = metav1.OwnerReference{APIVersion: "v1", Kind: "ConfigMap", Name: cm.Name, UID: cm.UID, Controller: ptr.To(true)}
			if err := r.submit(ctx, rn, tmpl, at(now)); err != nil {
				return err
			}
			runs[next] = rn
		}
		pods, err := r.Client.CoreV1().Pods(r.Namespace).List(ctx, metav1.ListOptions{LabelSelector: replayLabel})
		if err != nil {
			return err
		}
		live := map[string]*corev1.Pod{}
		for i := range pods.Items {
			live[pods.Items[i].Name] = &pods.Items[i]
		}
		for _, rn := range runs[:next] {
			if rn == nil || rn.pod == "" {
				continue
			}
			p := live[rn.pod]
			running := !rn.since.IsZero()
			switch {
			case rn.deleting:
				if p == nil {
					rn.pod = ""
				}
			case p != nil && p.DeletionTimestamp == nil && (p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded):
				return fmt.Errorf("pod %s ended by itself: %s", rn.pod, ended(p))
			case p == nil || p.DeletionTimestamp != nil:
				// Evicted: its owner would recreate it, with the work since its last checkpoint lost.
				if running {
					rn.left -= keptWork(at(now)-at(rn.since), rn.job.Checkpoint)
				}
				rn.out.Restarts++
				if err := r.submit(ctx, rn, tmpl, at(now)); err != nil {
					return err
				}
			case !running && p.Status.Phase == corev1.PodRunning:
				rn.since = now
				rn.out.Wait += at(now) - rn.queuedAt
				if rn.out.Started == 0 {
					rn.out.Started = at(now)
				}
				rn.out.Device = r.device(ctx, p)
			case running && at(now)-at(rn.since) >= rn.left:
				if err := r.delete(ctx, rn.pod); err != nil {
					return err
				}
				if err := r.Client.CoreV1().ConfigMaps(r.Namespace).Delete(ctx, rn.owner.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
					return err
				}
				rn.deleting = true
				rn.out.Finished = at(now)
				done++
				emit(rn.out)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.Poll):
		}
	}
	return nil
}

// ended is why a pod stopped, as the kubelet reports it.
func ended(p *corev1.Pod) string {
	why := string(p.Status.Phase)
	if p.Status.Reason != "" {
		why += " " + p.Status.Reason + ": " + p.Status.Message
	}
	for _, c := range p.Status.ContainerStatuses {
		if t := c.State.Terminated; t != nil {
			why += fmt.Sprintf(", %s exited %d (%s: %s)", c.Name, t.ExitCode, t.Reason, t.Message)
		}
	}
	return why
}

func keptWork(progress, checkpoint float64) float64 {
	if checkpoint <= 0 {
		return 0
	}
	return math.Floor(progress/checkpoint) * checkpoint
}

func (r Config) submit(ctx context.Context, rn *run, tmpl string, now float64) error {
	rn.attempt++
	rn.pod = fmt.Sprintf("replay-%05d-%d", rn.index, rn.attempt)
	rn.queuedAt, rn.since = now, time.Time{}
	j := rn.job
	ann := map[string]string{
		controller.AnnMemory: strconv.FormatFloat(j.MemoryGB, 'f', -1, 64),
		controller.AnnClass:  j.Class.String(),
	}
	if j.Class != planner.Pinned && j.Checkpoint > 0 {
		ann[controller.AnnCheckpoint] = strconv.FormatFloat(j.Checkpoint/r.Speedup, 'f', -1, 64) // the controller sees wall time
	}
	if j.MinSM > 0 {
		ann[controller.AnnMinSM] = strconv.Itoa(j.MinSM)
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: rn.pod, Namespace: r.Namespace, Annotations: ann,
			Labels: map[string]string{replayLabel: "true"}, OwnerReferences: []metav1.OwnerReference{rn.owner}},
		Spec: corev1.PodSpec{
			RestartPolicy:   corev1.RestartPolicyNever,
			Tolerations:     r.Tolerations,
			SchedulingGates: []corev1.PodSchedulingGate{{Name: controller.Gate}},
			ResourceClaims:  []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimTemplateName: ptr.To(tmpl)}},
			Containers: []corev1.Container{{
				Name: "job", Image: r.Image,
				Resources: corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: "gpu"}}},
			}},
		},
	}
	_, err := r.Client.CoreV1().Pods(r.Namespace).Create(ctx, pod, metav1.CreateOptions{})
	return err
}

func (r Config) delete(ctx context.Context, pod string) error {
	err := r.Client.CoreV1().Pods(r.Namespace).Delete(ctx, pod, metav1.DeleteOptions{GracePeriodSeconds: ptr.To[int64](0)})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// device is the device the pod's claim was allocated, or "" if it cannot be read.
func (r Config) device(ctx context.Context, p *corev1.Pod) string {
	for _, s := range p.Status.ResourceClaimStatuses {
		cl, err := r.Client.ResourceV1().ResourceClaims(r.Namespace).Get(ctx, ptr.Deref(s.ResourceClaimName, ""), metav1.GetOptions{})
		if err == nil && cl.Status.Allocation != nil && len(cl.Status.Allocation.Devices.Results) > 0 {
			res := cl.Status.Allocation.Devices.Results[0]
			return res.Pool + "/" + res.Device
		}
	}
	return ""
}

func (r Config) cleanup() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sel := metav1.ListOptions{LabelSelector: replayLabel}
	if pods, err := r.Client.CoreV1().Pods(r.Namespace).List(ctx, sel); err == nil {
		for _, p := range pods.Items {
			_ = r.delete(ctx, p.Name)
		}
	}
	if cms, err := r.Client.CoreV1().ConfigMaps(r.Namespace).List(ctx, sel); err == nil {
		for _, cm := range cms.Items {
			_ = r.Client.CoreV1().ConfigMaps(r.Namespace).Delete(ctx, cm.Name, metav1.DeleteOptions{})
		}
	}
}

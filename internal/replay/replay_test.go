package replay

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"

	"github.com/MiguelGarrido02/migpack/internal/controller"
	"github.com/MiguelGarrido02/migpack/internal/trace"
	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

// kubelet runs every pod it sees and evicts the first pod of job 1 once.
func kubelet(ctx context.Context, t *testing.T, c *fake.Clientset, evicted *sync.Once) {
	for ctx.Err() == nil {
		pods, _ := c.CoreV1().Pods("default").List(ctx, metav1.ListOptions{})
		for _, p := range pods.Items {
			if p.Status.Phase == "" {
				p.Status.Phase = corev1.PodRunning
				if _, err := c.CoreV1().Pods("default").UpdateStatus(ctx, &p, metav1.UpdateOptions{}); err != nil {
					t.Error(err)
				}
			} else if p.Name == "replay-00001-1" {
				evicted.Do(func() {
					time.Sleep(60 * time.Millisecond)
					_ = c.CoreV1().Pods("default").Delete(ctx, p.Name, metav1.DeleteOptions{})
				})
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestRunsEachJobForItsDurationAndRecreatesEvictedOnes(t *testing.T) {
	c := fake.NewClientset()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	go kubelet(ctx, t, c, &once)

	jobs := []trace.Job{
		{ID: "a", Arrival: 0, Duration: 10, MemoryGB: 10, Class: planner.Pinned},
		{ID: "b", Arrival: 5, Duration: 20, MemoryGB: 20, Class: planner.Preemptible, Checkpoint: 4},
	}
	r := Config{Client: c, Namespace: "default", DeviceClass: "mig.nvidia.com", Image: "busybox", Speedup: 100, Poll: time.Millisecond}
	var got []Outcome
	begin := time.Now()
	if err := r.Run(ctx, jobs, func(o Outcome) { got = append(got, o) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" || got[0].Restarts != 0 || got[1].Restarts != 1 {
		t.Fatalf("%+v", got)
	}
	// As in migpack-sim, a job waits from its arrival, not from when its pod was created.
	if a := got[0]; a.Wait != a.Started-a.Arrival {
		t.Errorf("a waited %v, but started %v after arriving", a.Wait, a.Started-a.Arrival)
	}
	// b ran about 6 trace seconds before the eviction, kept the 4 up to its checkpoint, and
	// ran its remaining 16 after.
	if ran := got[1].Finished - got[1].Arrival - got[1].Wait; ran < 20 || ran > 25 {
		t.Errorf("b ran %.1f trace seconds in all", ran)
	}
	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("took %v", took)
	}

	pods, _ := c.CoreV1().Pods("default").List(ctx, metav1.ListOptions{})
	cms, _ := c.CoreV1().ConfigMaps("default").List(ctx, metav1.ListOptions{})
	if len(pods.Items)+len(cms.Items) != 0 {
		t.Errorf("left %d pods and %d config maps", len(pods.Items), len(cms.Items))
	}
	// A forced deletion would free the claim before the kubelet has unprepared the device.
	for _, a := range c.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok && a.GetResource().Resource == "pods" && ptr.Deref(d.GetDeleteOptions().GracePeriodSeconds, -1) == 0 {
			t.Fatalf("%s deleted with no grace period", d.GetName())
		}
	}
	if _, err := c.ResourceV1().ResourceClaimTemplates("default").Get(ctx, "migpack-mig.nvidia.com", metav1.GetOptions{}); err != nil {
		t.Error(err)
	}
}

// A pod that fails by itself, as one whose image cannot start does, stops the replay rather
// than being recreated forever.
func TestStopsOnAPodThatFailsByItself(t *testing.T) {
	c := fake.NewClientset()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			pods, _ := c.CoreV1().Pods("default").List(ctx, metav1.ListOptions{})
			for _, p := range pods.Items {
				if p.Status.Phase == "" {
					p.Status.Phase = corev1.PodFailed
					p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "job", State: corev1.ContainerState{
						Terminated: &corev1.ContainerStateTerminated{ExitCode: 128, Reason: "StartError", Message: `exec: "sleep": executable file not found`}}}}
					_, _ = c.CoreV1().Pods("default").UpdateStatus(ctx, &p, metav1.UpdateOptions{})
				}
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	r := Config{Client: c, Namespace: "default", DeviceClass: "mig.nvidia.com", Image: "pause", Speedup: 100, Poll: time.Millisecond}
	err := r.Run(ctx, []trace.Job{{ID: "a", Duration: 10, MemoryGB: 10}}, func(Outcome) {})
	if err == nil || ctx.Err() != nil || !strings.Contains(err.Error(), "StartError") {
		t.Fatalf("%v", err)
	}
	if pods, _ := c.CoreV1().Pods("default").List(context.Background(), metav1.ListOptions{}); len(pods.Items) != 0 {
		t.Errorf("left %d pods", len(pods.Items))
	}
}

func TestPodsAskMigpackForTheJob(t *testing.T) {
	c := fake.NewClientset()
	rn := &run{job: trace.Job{MemoryGB: 40, MinSM: 4, Class: planner.Preemptible, Checkpoint: 600}, index: 3}
	r := Config{Client: c, Namespace: "default", Image: "busybox", Speedup: 60}
	if err := r.submit(context.Background(), rn, "t", 0); err != nil {
		t.Fatal(err)
	}
	p, err := c.CoreV1().Pods("default").Get(context.Background(), "replay-00003-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	a := p.Annotations
	if a[controller.AnnMemory] != "40" || a[controller.AnnMinSM] != "4" || a[controller.AnnClass] != "preemptible" ||
		a[controller.AnnCheckpoint] != "10" || len(p.Spec.SchedulingGates) != 1 {
		t.Errorf("%v %v", a, p.Spec.SchedulingGates)
	}
	// The default image, pause, holds no shell tools: a command would fail to start.
	if c := p.Spec.Containers[0]; c.Image != "busybox" || len(c.Command)+len(c.Args) > 0 {
		t.Errorf("container %s runs %v %v", c.Image, c.Command, c.Args)
	}
}

func TestRefusesBadTiming(t *testing.T) {
	for _, r := range []Config{{Speedup: 0, Poll: time.Second}, {Speedup: 10}} {
		r.Client, r.Namespace = fake.NewClientset(), "default"
		if err := r.Run(context.Background(), nil, func(Outcome) {}); err == nil {
			t.Errorf("speedup %v, poll %v accepted", r.Speedup, r.Poll)
		}
	}
}

func TestKeptWork(t *testing.T) {
	for _, c := range []struct{ progress, every, want float64 }{{9, 4, 8}, {3, 4, 0}, {9, 0, 0}} {
		if got := keptWork(c.progress, c.every); got != c.want {
			t.Errorf("keptWork(%v, %v) = %v", c.progress, c.every, got)
		}
	}
}

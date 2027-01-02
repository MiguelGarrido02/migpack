// Command migpack submits jobs that ask for GPU memory rather than a MIG profile, and shows
// how migpack has laid them out.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"

	"github.com/MiguelGarrido02/migpack/internal/controller"
	"github.com/MiguelGarrido02/migpack/internal/metrics"
	"github.com/MiguelGarrido02/migpack/internal/replay"
	"github.com/MiguelGarrido02/migpack/internal/trace"
	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

const usage = `usage:
  migpack submit -memory GB [-class pinned|preemptible|migratable] [-checkpoint 10m]
                 [-min-sm N] [-tolerate TAINT-KEY]... [-queue KUEUE-QUEUE] [-name NAME] [-n NAMESPACE]
                 IMAGE [COMMAND...]
  migpack status
  migpack replay -trace FILE.csv [-speedup 60] [-limit N] [-tolerate TAINT-KEY]... [-n NAMESPACE]`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "migpack:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	kubeconfig := fs.String("kubeconfig", "", "kubeconfig file")
	kubecontext := fs.String("context", "", "kubeconfig context; the current one by default")
	ns := fs.String("n", "", "namespace; the kubeconfig's by default")
	switch args[0] {
	case "submit":
		memory := fs.Float64("memory", 0, "GB of GPU memory the job needs")
		class := fs.String("class", "pinned", "what migpack may do to make room: pinned, preemptible or migratable")
		checkpoint := fs.Duration("checkpoint", 0, "how often the job checkpoints, for preemptible jobs")
		minSM := fs.Int("min-sm", 0, "compute slices the job needs at least")
		name := fs.String("name", "", "job name; generated if empty")
		queue := fs.String("queue", "", "Kueue LocalQueue to submit through; none by default")
		deviceClass := fs.String("device-class", "mig.nvidia.com", "device class of MIG instances")
		tolerate := tolerations(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if _, err := planner.ParseClass(*class); err != nil {
			return err
		}
		if !(*memory > 0) || math.IsInf(*memory, 0) || fs.NArg() == 0 {
			return errors.New(usage)
		}
		client, namespace, err := connect(*kubeconfig, *kubecontext, *ns)
		if err != nil {
			return err
		}
		ann := map[string]string{controller.AnnMemory: strconv.FormatFloat(*memory, 'f', -1, 64), controller.AnnClass: *class}
		if *checkpoint > 0 {
			ann[controller.AnnCheckpoint] = strconv.FormatFloat(checkpoint.Seconds(), 'f', -1, 64)
		}
		if *minSM > 0 {
			ann[controller.AnnMinSM] = strconv.Itoa(*minSM)
		}
		var labels map[string]string
		if *queue != "" {
			labels = map[string]string{"kueue.x-k8s.io/queue-name": *queue}
		}
		return submit(client, namespace, *name, *deviceClass, labels, ann, *tolerate, fs.Args())
	case "status":
		driver := fs.String("driver", "gpu.nvidia.com", "DRA driver that publishes MIG devices")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		client, _, err := connect(*kubeconfig, *kubecontext, *ns)
		if err != nil {
			return err
		}
		return status(client, *driver)
	case "replay":
		path := fs.String("trace", "", "trace CSV, as migpack-sim trace writes")
		speedup := fs.Float64("speedup", 60, "trace seconds per second")
		limit := fs.Int("limit", 0, "replay only the first N jobs; all by default")
		image := fs.String("image", "registry.k8s.io/pause:3.10", "image of the pods, which must run until deleted")
		deviceClass := fs.String("device-class", "mig.nvidia.com", "device class of MIG instances")
		poll := fs.Duration("poll", 200*time.Millisecond, "how often to look at the pods, which bounds the replay's timing error")
		tolerate := tolerations(fs)
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *path == "" || fs.NArg() > 0 {
			return errors.New(usage)
		}
		f, err := os.Open(*path)
		if err != nil {
			return err
		}
		jobs, err := trace.ReadCSV(f)
		f.Close()
		if err != nil {
			return err
		}
		if *limit > 0 && *limit < len(jobs) {
			jobs = jobs[:*limit]
		}
		client, namespace, err := connect(*kubeconfig, *kubecontext, *ns)
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		r := replay.Config{Client: client, Namespace: namespace, DeviceClass: *deviceClass, Image: *image,
			Speedup: *speedup, Tolerations: *tolerate, Poll: *poll}
		return replayed(ctx, r, jobs)
	}
	return errors.New(usage)
}

func tolerations(fs *flag.FlagSet) *[]corev1.Toleration {
	var out []corev1.Toleration
	fs.Func("tolerate", "tolerate taints with this key, as GPU nodes often have; repeatable", func(k string) error {
		out = append(out, corev1.Toleration{Key: k, Operator: corev1.TolerationOpExists})
		return nil
	})
	return &out
}

// replayed prints one JSON line per finished job, then a summary in migpack-sim's terms.
func replayed(ctx context.Context, r replay.Config, jobs []trace.Job) error {
	enc := json.NewEncoder(os.Stdout)
	var waits, jcts []float64
	sum := struct {
		Jobs      int             `json:"jobs"`
		Completed int             `json:"completed"`
		Restarts  int             `json:"restarts"`
		Makespan  float64         `json:"makespan"`
		Wait      metrics.Summary `json:"wait"`
		JCT       metrics.Summary `json:"jct"`
	}{Jobs: len(jobs)}
	err := r.Run(ctx, jobs, func(o replay.Outcome) {
		_ = enc.Encode(o)
		sum.Completed++
		sum.Restarts += o.Restarts
		sum.Makespan = max(sum.Makespan, o.Finished)
		waits = append(waits, o.Wait)
		jcts = append(jcts, o.Finished-o.Arrival)
	})
	sum.Wait, sum.JCT = metrics.Summarize(waits), metrics.Summarize(jcts)
	b, _ := json.Marshal(sum)
	fmt.Fprintln(os.Stderr, string(b))
	return err
}

func connect(kubeconfig, kubecontext, ns string) (kubernetes.Interface, string, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: kubecontext, Context: clientcmdapi.Context{Namespace: ns}})
	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, "", err
	}
	namespace, _, err := cc.Namespace()
	if err != nil {
		return nil, "", err
	}
	cfg.QPS, cfg.Burst = 50, 100 // a replay polls, creates and deletes faster than client-go's 5
	client, err := kubernetes.NewForConfig(cfg)
	return client, namespace, err
}

// submit runs the command as a Job whose pod claims one MIG instance through migpack, from a
// template per device class. A pod that migpack evicts to make room does not count as a failure.
func submit(client kubernetes.Interface, ns, name, deviceClass string, labels, ann map[string]string, tolerate []corev1.Toleration, command []string) error {
	ctx := context.Background()
	tmpl, err := controller.EnsureTemplate(ctx, client, ns, deviceClass)
	if err != nil {
		return err
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Spec: batchv1.JobSpec{
			BackoffLimit: ptr.To[int32](3),
			PodFailurePolicy: &batchv1.PodFailurePolicy{Rules: []batchv1.PodFailurePolicyRule{{
				Action:          batchv1.PodFailurePolicyActionIgnore,
				OnPodConditions: []batchv1.PodFailurePolicyOnPodConditionsPattern{{Type: corev1.DisruptionTarget}},
			}}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Annotations: ann},
				Spec: corev1.PodSpec{
					RestartPolicy:   corev1.RestartPolicyNever,
					Tolerations:     tolerate,
					SchedulingGates: []corev1.PodSchedulingGate{{Name: controller.Gate}},
					ResourceClaims:  []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimTemplateName: ptr.To(tmpl)}},
					Containers: []corev1.Container{{
						Name: "job", Image: command[0], Args: command[1:],
						Resources: corev1.ResourceRequirements{Claims: []corev1.ResourceClaim{{Name: "gpu"}}},
					}},
				},
			},
		},
	}
	if name == "" {
		job.GenerateName = "migpack-"
	}
	created, err := client.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	fmt.Printf("job %s/%s submitted for %s GB\n", ns, created.Name, ann[controller.AnnMemory])
	return nil
}

// status prints the whole cluster: GPUs and queue are not per namespace.
func status(client kubernetes.Interface, driver string) error {
	ctx := context.Background()
	pods, err := client.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	claims, err := client.ResourceV1().ResourceClaims("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	rs, err := client.ResourceV1().ResourceSlices().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	st := controller.State{Pods: pods.Items, Claims: claims.Items, Slices: rs.Items}
	return controller.Describe(os.Stdout, st, driver, time.Now())
}

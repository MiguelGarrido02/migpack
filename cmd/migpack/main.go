// Command migpack submits jobs that ask for GPU memory rather than a MIG profile, and shows
// how migpack has laid them out.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/utils/ptr"

	"github.com/MiguelGarrido02/migpack/internal/controller"
	"github.com/MiguelGarrido02/migpack/pkg/planner"
)

const usage = `usage:
  migpack submit -memory GB [-class pinned|preemptible|migratable] [-checkpoint 10m]
                 [-min-sm N] [-tolerate TAINT-KEY]... [-queue KUEUE-QUEUE] [-name NAME] [-n NAMESPACE]
                 IMAGE [COMMAND...]
  migpack status`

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
		var tolerate []corev1.Toleration
		fs.Func("tolerate", "tolerate taints with this key, as GPU nodes often have; repeatable", func(k string) error {
			tolerate = append(tolerate, corev1.Toleration{Key: k, Operator: corev1.TolerationOpExists})
			return nil
		})
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if _, err := planner.ParseClass(*class); err != nil {
			return err
		}
		if !(*memory > 0) || math.IsInf(*memory, 0) || fs.NArg() == 0 {
			return errors.New(usage)
		}
		client, namespace, err := connect(*kubeconfig, *ns)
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
		return submit(client, namespace, *name, *deviceClass, labels, ann, tolerate, fs.Args())
	case "status":
		driver := fs.String("driver", "gpu.nvidia.com", "DRA driver that publishes MIG devices")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		client, _, err := connect(*kubeconfig, *ns)
		if err != nil {
			return err
		}
		return status(client, *driver)
	}
	return errors.New(usage)
}

func connect(kubeconfig, ns string) (kubernetes.Interface, string, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{Context: clientcmdapi.Context{Namespace: ns}})
	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, "", err
	}
	namespace, _, err := cc.Namespace()
	if err != nil {
		return nil, "", err
	}
	client, err := kubernetes.NewForConfig(cfg)
	return client, namespace, err
}

// submit runs the command as a Job whose pod claims one MIG instance through migpack, from a
// template per device class. A pod that migpack evicts to make room does not count as a failure.
func submit(client kubernetes.Interface, ns, name, deviceClass string, labels, ann map[string]string, tolerate []corev1.Toleration, command []string) error {
	ctx := context.Background()
	tmpl := &resourceapi.ResourceClaimTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "migpack-" + deviceClass, Namespace: ns},
		Spec: resourceapi.ResourceClaimTemplateSpec{Spec: resourceapi.ResourceClaimSpec{Devices: resourceapi.DeviceClaim{
			Requests: []resourceapi.DeviceRequest{{Name: "gpu", Exactly: &resourceapi.ExactDeviceRequest{DeviceClassName: deviceClass}}},
		}}},
	}
	if _, err := client.ResourceV1().ResourceClaimTemplates(ns).Create(ctx, tmpl, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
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
					ResourceClaims:  []corev1.PodResourceClaim{{Name: "gpu", ResourceClaimTemplateName: ptr.To(tmpl.Name)}},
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

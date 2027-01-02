package controller

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Describe prints each GPU's memory slices with the jobs holding them, then the queue.
func Describe(w io.Writer, st State, driver string, now time.Time) error {
	inv, _ := newInventory(st.Slices, driver)
	c := &Controller{Driver: driver}
	c.init()
	cluster, owners := c.snapshot(inv, st, now)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "GPU\tMODEL\tSLICES\tJOBS")
	for g, gpu := range cluster {
		cells := []byte(strings.Repeat(".", 8))
		for i := range 8 {
			if gpu.Reserved&(1<<i) != 0 {
				cells[i] = '*'
			}
		}
		var jobs []string
		for i, in := range gpu.Instances {
			label := byte('A' + i%26)
			pr := gpu.Model.Profiles[in.Profile]
			for s := in.Start; s < in.Start+pr.MemSlices; s++ {
				cells[s] = label
			}
			name := in.Job
			if owners[g][i] == nil {
				name += " (releasing)"
			}
			jobs = append(jobs, fmt.Sprintf("%c=%s %s", label, name, pr.Name))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", inv.gpus[g].id, gpu.Model.Name, cells, strings.Join(jobs, ", "))
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	var pods []*corev1.Pod
	for i := range st.Pods {
		if p := &st.Pods[i]; gated(p) && p.DeletionTimestamp == nil {
			pods = append(pods, p)
		}
	}
	slices.SortFunc(pods, func(a, b *corev1.Pod) int {
		return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), cmp.Compare(key(a), key(b)))
	})
	var queued []string
	for _, p := range pods {
		line := fmt.Sprintf("%s\t%s GB\t%s", key(p), p.Annotations[AnnMemory], now.Sub(p.CreationTimestamp.Time).Round(time.Second))
		if t := p.Annotations[AnnTarget]; t != "" {
			line += "\ttarget " + t
		}
		queued = append(queued, line)
	}
	if len(queued) == 0 {
		return nil
	}
	fmt.Fprintln(w)
	tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "QUEUED\tMEMORY\tWAITING")
	for _, l := range queued {
		fmt.Fprintln(tw, l)
	}
	return tw.Flush()
}

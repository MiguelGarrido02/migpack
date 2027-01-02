package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
)

// Run reconciles on every change to pods, claims, nodes, slices or device classes, and at least
// once per resync so that waiting thresholds are noticed.
func (c *Controller) Run(ctx context.Context, resync time.Duration) error {
	c.init()
	f := informers.NewSharedInformerFactory(c.Client, 0)
	pods, claims, nodes := f.Core().V1().Pods(), f.Resource().V1().ResourceClaims(), f.Core().V1().Nodes()
	rslices, classes := f.Resource().V1().ResourceSlices(), f.Resource().V1().DeviceClasses()

	poke := make(chan struct{}, 1)
	notify := func(any) {
		select {
		case poke <- struct{}{}:
		default:
		}
	}
	h := cache.ResourceEventHandlerFuncs{AddFunc: notify, UpdateFunc: func(_, o any) { notify(o) }, DeleteFunc: notify}
	for _, inf := range []cache.SharedIndexInformer{pods.Informer(), claims.Informer(), nodes.Informer(), rslices.Informer(), classes.Informer()} {
		if _, err := inf.AddEventHandler(h); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	f.Start(ctx.Done())
	defer f.Shutdown()
	defer cancel() // first: Shutdown waits for the informers to stop, even on a panic
	for typ, ok := range f.WaitForCacheSync(ctx.Done()) {
		if !ok {
			return fmt.Errorf("cache for %v did not sync", typ)
		}
	}
	c.Log.Info("controller started", "driver", c.Driver, "deviceClass", c.DeviceClass)

	tick := time.NewTicker(resync)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-poke:
		case <-tick.C:
		}
		st, err := state(pods.Lister().List, claims.Lister().List, nodes.Lister().List, rslices.Lister().List, classes.Lister().List)
		if err != nil {
			return err
		}
		if err := c.Reconcile(ctx, st); err != nil {
			c.Log.Error("reconcile", "err", err)
		}
	}
}

func state(
	pods func(labels.Selector) ([]*corev1.Pod, error),
	claims func(labels.Selector) ([]*resourceapi.ResourceClaim, error),
	nodes func(labels.Selector) ([]*corev1.Node, error),
	rslices func(labels.Selector) ([]*resourceapi.ResourceSlice, error),
	classes func(labels.Selector) ([]*resourceapi.DeviceClass, error),
) (State, error) {
	var st State
	var err error
	if st.Pods, err = values(pods); err != nil {
		return st, err
	}
	if st.Claims, err = values(claims); err != nil {
		return st, err
	}
	if st.Nodes, err = values(nodes); err != nil {
		return st, err
	}
	if st.Slices, err = values(rslices); err != nil {
		return st, err
	}
	st.Classes, err = values(classes)
	return st, err
}

func values[T any](list func(labels.Selector) ([]*T, error)) ([]T, error) {
	ps, err := list(labels.Everything())
	out := make([]T, len(ps))
	for i, p := range ps {
		out[i] = *p
	}
	return out, err
}

package kubernetes

import (
	"context"
	"slices"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// NeverDone reports a pod in phase Succeeded whose workload has no end. Its containers
// restart, so something else ended the pod.
func NeverDone(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded && len(p.OwnerReferences) > 0 &&
		slices.Contains([]string{"ReplicaSet", "StatefulSet", "DaemonSet", "ReplicationController"}, p.OwnerReferences[0].Kind)
}

// AsEvicted returns such a pod as the failed one that it is when it was evicted, and any
// other pod as it is. A program that ends with 0 at its eviction leaves the phase
// Succeeded, mostly without a reason, and then only an event has the text of the kubelet.
func AsEvicted(p *corev1.Pod, events []corev1.Event) *corev1.Pod {
	if !NeverDone(p) {
		return p
	}
	reason, message := p.Status.Reason, p.Status.Message
	var last *corev1.Event
	for i := range events {
		e := &events[i]
		o := e.InvolvedObject
		if e.Reason != ReasonEvicted || o.Kind != "Pod" || o.Namespace != p.Namespace || o.Name != p.Name || o.UID != "" && p.UID != "" && o.UID != p.UID {
			continue
		}
		if last == nil || EventTime(last).Before(EventTime(e)) {
			last = e
		}
	}
	if last != nil && reason != ReasonEvicted {
		reason, message = ReasonEvicted, last.Message
	}
	if reason != ReasonEvicted {
		return p
	}
	if message == "" && last != nil {
		message = last.Message
	}
	out := *p
	out.Status.Phase, out.Status.Reason, out.Status.Message = corev1.PodFailed, reason, message
	return &out
}

func (c *run) asEvicted(ctx context.Context, p *corev1.Pod) *corev1.Pod {
	if !NeverDone(p) {
		return p
	}
	// It fills the cache. When it is refused, the report says so.
	_, _ = c.eventsFor(ctx, p.Namespace, "Pod", p.Name, api.Window{})
	return AsEvicted(p, c.events[p.Namespace].items)
}

// endedAs keeps the phase that the API has, when AsEvicted changed it.
func endedAs(o model.Observation, listed *corev1.Pod) model.Observation {
	if string(listed.Status.Phase) != o.Payload["phase"] {
		o.Payload["api_phase"] = string(listed.Status.Phase)
	}
	return o
}

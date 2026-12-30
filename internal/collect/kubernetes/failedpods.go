package kubernetes

import (
	"context"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// maxFailedPods bounds how many failed pods of one workload are read in full. An evicted
// pod stays until somebody deletes it, and the hundredth says what the first one did.
const maxFailedPods = 3

// collectPods reads the pods of a target. Of the failed ones only the newest are read in
// full. The others count, with what the list says about them.
func (c *run) collectPods(ctx context.Context, scope *collect.ScopePlan, pods []*corev1.Pod) (obs []model.Observation, refs []model.SourceRef) {
	failed := map[model.ResourceRef][]*corev1.Pod{}
	for _, p := range pods {
		if p.Status.Phase == corev1.PodFailed {
			w := WorkloadOf(p)
			failed[w] = append(failed[w], p)
		}
	}
	brief := map[*corev1.Pod]bool{}
	for _, l := range failed {
		if len(l) <= maxFailedPods {
			continue
		}
		sort.SliceStable(l, func(i, j int) bool { return FailedAt(l[i]).After(FailedAt(l[j])) })
		for _, p := range l[maxFailedPods:] {
			brief[p] = true
		}
		c.blind = append(c.blind, blindSpot{resource: "all failed pods", namespace: l[0].Namespace, lost: "the logs and the surroundings of the older ones", need: needTrouble,
			reason: fmt.Sprintf("only the newest %d of %d failed pods are read in full", maxFailedPods, len(l))})
	}
	for _, p := range pods {
		if brief[p] {
			obs = append(obs, c.briefly(ctx, p)...)
			continue
		}
		if o, r, err := c.collectPod(ctx, scope, p.Namespace, p.Name); err == nil { // it may be deleted by now
			obs, refs = append(obs, o...), append(refs, r...)
		}
	}
	return obs, refs
}

func ownedPods(pods []corev1.Pod, kind string, uid types.UID) (out []*corev1.Pod) {
	for i := range pods {
		if ownedBy(pods[i].OwnerReferences, kind, uid) {
			out = append(out, &pods[i])
		}
	}
	return out
}

// briefly asks for nothing that belongs to this pod alone.
func (c *run) briefly(ctx context.Context, pod *corev1.Pod) []model.Observation {
	res := model.ResourceRef{Kind: "pod", Namespace: pod.Namespace, Name: pod.Name}
	ref := model.SourceRef{System: "k8s", Query: "list pods"}
	return append([]model.Observation{podStateObservation(pod, res, ref, c.now)}, c.ownerChainObservations(ctx, pod, res, ref)...)
}

// FailedAt is when a failed pod stopped. An evicted pod may have no container
// statuses left, but its conditions changed when it was evicted.
func FailedAt(p *corev1.Pod) time.Time {
	at := p.CreationTimestamp.Time
	for _, c := range p.Status.Conditions {
		if c.LastTransitionTime.After(at) {
			at = c.LastTransitionTime.Time
		}
	}
	for _, s := range p.Status.ContainerStatuses {
		if t := s.State.Terminated; t != nil && t.FinishedAt.After(at) {
			at = t.FinishedAt.Time
		}
	}
	return at
}

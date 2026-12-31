package kubernetes

import (
	"context"
	"fmt"
	"slices"
	"sort"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// maxFailedPods bounds how many failed pods of one workload are read in full, next to the
// oldest one: when one worker of a Job dies, the others end because of it. An evicted
// pod stays until somebody deletes it, and the hundredth says what the first one did.
const maxFailedPods = 3

// collectPods reads the pods of a target. Of the failed ones only the newest and the
// oldest are read in full. The others count, with what the list says about them.
func (c *run) collectPods(ctx context.Context, scope *collect.ScopePlan, pods []*corev1.Pod) (obs []model.Observation, refs []model.SourceRef) {
	failed := map[model.ResourceRef][]*corev1.Pod{}
	listed := map[*corev1.Pod]*corev1.Pod{}
	pods = slices.Clone(pods)
	for i, p := range pods {
		p = c.asEvicted(ctx, p)
		listed[p], pods[i] = pods[i], p
		if p.Status.Phase == corev1.PodFailed {
			w := WorkloadOf(p)
			failed[w] = append(failed[w], p)
		}
	}
	brief := map[*corev1.Pod]bool{}
	for _, l := range failed {
		if len(l) <= maxFailedPods+1 {
			continue
		}
		sort.SliceStable(l, func(i, j int) bool { return FailedAt(l[i]).After(FailedAt(l[j])) })
		for _, p := range l[maxFailedPods : len(l)-1] {
			brief[p] = true
		}
		c.blind = append(c.blind, blindSpot{resource: fmt.Sprintf("%d of %d failed pods in full", len(l)-maxFailedPods-1, len(l)), namespace: l[0].Namespace, lost: "their logs, events and nodes", need: needTrouble,
			reason: fmt.Sprintf("only the newest %d and the oldest of %d failed pods are read in full", maxFailedPods, len(l))})
	}
	// A rule that looks at one pod of many takes the first one, so those with all of the
	// facts come first.
	var short []model.Observation
	for _, p := range pods {
		if brief[p] {
			short = append(short, c.briefly(ctx, p, listed[p])...)
			continue
		}
		if o, r, err := c.collectPod(ctx, scope, p.Namespace, p.Name); err == nil { // it may be deleted by now
			obs, refs = append(obs, o...), append(refs, r...)
		}
	}
	return append(obs, short...), refs
}

func ownedPods(pods []corev1.Pod, kind string, uid types.UID) (out []*corev1.Pod) {
	for i := range pods {
		if ownedBy(pods[i].OwnerReferences, kind, uid) {
			out = append(out, &pods[i])
		}
	}
	return out
}

// briefly asks for nothing that belongs to this pod alone. What its containers were given
// is in the list too.
func (c *run) briefly(ctx context.Context, pod, listed *corev1.Pod) []model.Observation {
	res := model.ResourceRef{Kind: "pod", Namespace: pod.Namespace, Name: pod.Name}
	ref := model.SourceRef{System: "k8s", Query: "list pods"}
	obs := append([]model.Observation{endedAs(podStateObservation(pod, res, ref, c.now), listed)}, c.ownerChainObservations(ctx, pod, res, ref)...)
	for i, list := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for j := range list {
			if o := containerStateObservation(pod, &list[j], res, ref, i == 1, c.now); o.Kind == "container.terminated" {
				obs = append(obs, o)
			}
			obs = append(obs, c.containerSpec(ctx, pod, &list[j], res, ref, i == 1))
		}
	}
	return obs
}

// EndedByNode reports a failed pod that its node ended, because it was short of something,
// shut down or was lost. A limit of the pod itself, a preemption and a drain are no fault
// of the node.
func EndedByNode(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodFailed {
		return false
	}
	switch p.Status.Reason {
	case "Evicted":
		return !analyze.EvictedByOwnLimit(p.Status.Message)
	case "NodeLost", "NodeShutdown", "Shutdown", "Terminated":
		return true
	}
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.DisruptionTarget && c.Status == corev1.ConditionTrue &&
			(c.Reason == corev1.PodReasonTerminationByKubelet || c.Reason == "DeletionByPodGC" || c.Reason == "DeletionByTaintManager")
	})
}

package kubernetes

import (
	"context"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

const controlPlane = "kube-system"

// unseenByScheduler records a pod that no scheduler has looked at. Each scheduler that
// does, sets the condition PodScheduled, also when it finds no node.
func (c *run) unseenByScheduler(ctx context.Context, pod *corev1.Pod, res model.ResourceRef) []model.Observation {
	age := secondsSince(pod.CreationTimestamp.Time, c.now)
	if pod.Spec.NodeName != "" || pod.Status.Phase != corev1.PodPending || pod.DeletionTimestamp != nil || len(pod.Spec.SchedulingGates) > 0 || age < analyze.StartupGrace {
		return nil
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodScheduled {
			return nil
		}
	}
	name := pod.Spec.SchedulerName
	if name == "" {
		name = corev1.DefaultSchedulerName
	}
	p := map[string]any{"scheduler": name, "waiting_seconds": age}
	if name == corev1.DefaultSchedulerName {
		c.schedulerPods(ctx, p)
	}
	return []model.Observation{collect.NewObservation("scheduling.none", model.SourceRef{System: "k8s", Query: "read the conditions of the pod"}, pod.CreationTimestamp.Time, res, p, 1.0)}
}

// schedulerPods adds what the pods of kube-scheduler say. A managed cluster shows none of
// its control plane, so there a missing pod means nothing.
func (c *run) schedulerPods(ctx context.Context, p map[string]any) {
	pods, err := c.listPods(ctx, controlPlane)
	if err != nil {
		c.unreadFor(err, "pods", controlPlane, "whether kube-scheduler runs", needTrouble)
		return
	}
	total, ready := 0, 0
	for i := range pods {
		pod := &pods[i]
		switch {
		case strings.HasPrefix(pod.Name, "kube-apiserver"):
			p["control_plane"] = true
		case pod.Labels["component"] == "kube-scheduler" && pod.DeletionTimestamp == nil:
			total++
			if podReady(pod) {
				ready++
			} else {
				p["failing_pod"], p["failing_reason"] = pod.Name, PodProblem(pod)
			}
		}
	}
	p["total"], p["ready"] = total, ready
}

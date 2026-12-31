package kubernetes

import (
	"context"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

const controlPlane = "kube-system"

func (c *run) unseen(pod *corev1.Pod) bool {
	return pod.Spec.NodeName == "" && pod.Status.Phase == corev1.PodPending && pod.DeletionTimestamp == nil && len(pod.Spec.SchedulingGates) == 0 &&
		secondsSince(pod.CreationTimestamp.Time, c.now) >= analyze.StartupGrace &&
		!slices.ContainsFunc(pod.Status.Conditions, func(cond corev1.PodCondition) bool { return cond.Type == corev1.PodScheduled })
}

// waitsForScheduler reports a claim that gets its volume only after a scheduler chose a
// node for its pod. The events of the claim say so, or its storage class.
func (c *run) waitsForScheduler(ctx context.Context, pvc *corev1.PersistentVolumeClaim, evs []model.Observation) bool {
	for _, e := range evs {
		if r := e.Payload["reason"]; r == "WaitForFirstConsumer" || r == "WaitForPodScheduled" {
			return true
		}
	}
	name := pvc.Spec.StorageClassName
	if name == nil || *name == "" {
		return false
	}
	sc, err := c.client.StorageV1().StorageClasses().Get(ctx, *name, metav1.GetOptions{})
	c.unreadFor(err, "storageclasses", "", "whether a volume claim waits for the scheduler", "")
	return err == nil && sc.VolumeBindingMode != nil && *sc.VolumeBindingMode == storagev1.VolumeBindingWaitForFirstConsumer
}

// unseenByScheduler records a pod that no scheduler has looked at. Each scheduler that
// does, sets the condition PodScheduled, also when it finds no node.
func (c *run) unseenByScheduler(ctx context.Context, pod *corev1.Pod, res model.ResourceRef) []model.Observation {
	if !c.unseen(pod) {
		return nil
	}
	age := secondsSince(pod.CreationTimestamp.Time, c.now)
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

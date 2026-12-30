package kubernetes

import (
	"context"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// What is paused on purpose: a Job that waits for a queue, and a workload that a
// controller scaled to 0. Starting either by hand works against that controller.

const (
	// https://kueue.sigs.k8s.io/docs/tasks/run/jobs/
	kueueQueueLabel = "kueue.x-k8s.io/queue-name"
	// https://kueue.sigs.k8s.io/docs/reference/labels-and-annotations/
	kueueJobUIDLabel = "kueue.x-k8s.io/job-uid"
)

// kueueVersions are the versions of the Workload API, newest first. Kueue 0.14
// and older only serve v1beta1.
var kueueVersions = []string{"v1beta2", "v1beta1"}

var (
	kueueWorkloadGVR = schema.GroupVersionResource{Group: "kueue.x-k8s.io", Resource: "workloads"}
	scaledObjectGVR  = schema.GroupVersionResource{Group: "keda.sh", Version: "v1alpha1", Resource: "scaledobjects"}
)

// refusedRead reports a read that did not work, and what is not known
// without it. It has no time, so it stays out of the timeline.
func refusedRead(gvr schema.GroupVersionResource, res model.ResourceRef, unknown string) model.Observation {
	name := gvr.Resource + "." + gvr.Group
	return collect.NewObservation("read.refused", model.SourceRef{System: "k8s", Query: "list " + name}, time.Time{}, res,
		map[string]any{"refused_api": name, "refused_for": unknown}, 1.0)
}

// pausedJob adds who holds a suspended Job back: a queue or a controller. It adds
// nothing when nobody is named, because then a person may have done it. The
// result is false when the reason of the queue could not be read.
func (c *run) pausedJob(ctx context.Context, job *batchv1.Job, facts map[string]any) bool {
	// https://kubernetes.io/docs/concepts/workloads/controllers/job/#delegation-of-managing-a-job-object-to-external-controller
	if by := deref(job.Spec.ManagedBy); by != "" && by != batchv1.JobControllerName {
		facts["managed_by"] = by
	}
	queue := job.Labels[kueueQueueLabel]
	if queue == "" {
		return true
	}
	facts["queue"] = queue
	w, err := c.kueueWorkload(ctx, job)
	if w != nil {
		facts["queue_state"], facts["queue_reason"], facts["queue_message"] = queueState(w)
	}
	return err == nil
}

// kueueWorkload finds the Workload that Kueue made for a Job, or nil.
func (c *run) kueueWorkload(ctx context.Context, job *batchv1.Job) (*unstructured.Unstructured, error) {
	if c.dyn == nil {
		return nil, nil
	}
	for _, v := range kueueVersions {
		list, err := c.dyn.Resource(kueueWorkloadGVR.GroupResource().WithVersion(v)).Namespace(job.Namespace).List(ctx, metav1.ListOptions{LabelSelector: kueueJobUIDLabel + "=" + string(job.UID)})
		if apierrors.IsNotFound(err) {
			continue // this version is not served
		}
		if err != nil {
			return nil, err
		}
		var newest *unstructured.Unstructured
		for i := range list.Items {
			w := &list.Items[i]
			if status, _, _ := workloadCondition(w, "Finished"); status == "True" {
				continue
			}
			if newest == nil || newest.GetCreationTimestamp().Time.Before(w.GetCreationTimestamp().Time) {
				newest = w
			}
		}
		return newest, nil
	}
	return nil, nil
}

// queueState reads how far a Workload is. The conditions are described in
// https://kueue.sigs.k8s.io/docs/concepts/workload/
func queueState(w *unstructured.Unstructured) (state, reason, message string) {
	evicted, evictedReason, evictedMessage := workloadCondition(w, "Evicted")
	reserved, waitReason, waitMessage := workloadCondition(w, "QuotaReserved")
	admitted, checkReason, checkMessage := workloadCondition(w, "Admitted")
	active, set, _ := unstructured.NestedBool(w.Object, "spec", "active")
	switch {
	case set && !active:
		return "deactivated", evictedReason, evictedMessage
	case admitted == "True":
		return "admitted", "", ""
	case reserved == "True":
		return "checks", checkReason, checkMessage
	case evicted == "True":
		return "evicted", evictedReason, evictedMessage
	}
	return "waiting", waitReason, waitMessage
}

func workloadCondition(u *unstructured.Unstructured, typ string) (status, reason, message string) {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, x := range conds {
		if m, _ := x.(map[string]any); m["type"] == typ {
			status, _ = m["status"].(string)
			reason, _ = m["reason"].(string)
			message, _ = m["message"].(string)
		}
	}
	return status, reason, message
}

// zeroMarker is an annotation that a tool puts on what it scales to 0.
type zeroMarker struct {
	tool, annotation string
	value            string // "" accepts any value
	ends             string // when the tool scales it up again
}

// zeroMarkers are on the workload itself. Add one only if the tool documents the
// annotation, sets it when it scales down and removes it afterwards.
var zeroMarkers = []zeroMarker{
	// https://github.com/gardener/dependency-watchdog/blob/master/docs/concepts/prober.md
	// Its other annotation, .../replicas, can stay behind after the scale-up.
	{tool: "dependency-watchdog", annotation: "dependency-watchdog.gardener.cloud/meltdown-protection-active",
		ends: "It scales it up again when the nodes renew their leases at the API server"},
	// https://github.com/caas-team/py-kube-downscaler
	// https://github.com/caas-team/GoKubeDownscaler (its docs call it an internal
	// annotation, and removeOriginalReplicas takes it away after the scale-up)
	{tool: "kube-downscaler", annotation: "downscaler/original-replicas",
		ends: "It scales it up again when the configured downtime is over"},
}

// scaledObjectMarker is on the ScaledObject of the workload. The annotation
// autoscaling.keda.sh/paused keeps the replicas as they are, so it does not say
// that 0 was the plan.
// https://keda.sh/docs/latest/concepts/scaling-deployments/#pausing-autoscaling
var scaledObjectMarker = zeroMarker{tool: "KEDA", annotation: "autoscaling.keda.sh/paused-replicas", value: "0",
	ends: "The pause ends when the annotation autoscaling.keda.sh/paused-replicas is removed from its ScaledObject"}

func (m *zeroMarker) on(annotations map[string]string) bool {
	v, ok := annotations[m.annotation]
	return ok && (m.value == "" || v == m.value)
}

func (m *zeroMarker) record(payload map[string]any) {
	if m != nil {
		payload["scaled_down_by"], payload["scaled_down_until"] = m.tool, m.ends
	}
}

// onPurpose returns the marker of the controller that scaled a workload to 0, or
// nil. Call it only for a workload that has 0 replicas.
func (c *run) onPurpose(ctx context.Context, kind, ns, name string, annotations map[string]string) *zeroMarker {
	for i := range zeroMarkers {
		if zeroMarkers[i].on(annotations) {
			return &zeroMarkers[i]
		}
	}
	objects, err := c.scaledObjects(ctx, ns)
	if err != nil {
		c.unreadPauses[ns] = true
		return nil
	}
	for i := range objects {
		target, _, _ := unstructured.NestedString(objects[i].Object, "spec", "scaleTargetRef", "name")
		targetKind, _, _ := unstructured.NestedString(objects[i].Object, "spec", "scaleTargetRef", "kind")
		if targetKind == "" {
			targetKind = "Deployment" // the default of KEDA
		}
		if target == name && strings.EqualFold(targetKind, kind) && scaledObjectMarker.on(objects[i].GetAnnotations()) {
			return &scaledObjectMarker
		}
	}
	return nil
}

// scaledObjects lists the ScaledObjects of a namespace. Discovery comes first,
// because without permission a cluster without KEDA answers 403 and not 404.
func (c *run) scaledObjects(ctx context.Context, ns string) ([]unstructured.Unstructured, error) {
	if c.dyn == nil {
		return nil, nil
	}
	if c.keda == nil {
		_, err := c.client.Discovery().ServerResourcesForGroupVersion(scaledObjectGVR.GroupVersion().String())
		served := !apierrors.IsNotFound(err)
		c.keda = &served
	}
	if !*c.keda {
		return nil, nil
	}
	return c.custom(ctx, scaledObjectGVR, ns)
}

// unreadPauseObservations says that KEDA may have paused what is at 0.
func (c *run) unreadPauseObservations(target model.ResourceRef) []model.Observation {
	if len(c.unreadPauses) == 0 {
		return nil
	}
	return []model.Observation{refusedRead(scaledObjectGVR, target, "pause")}
}

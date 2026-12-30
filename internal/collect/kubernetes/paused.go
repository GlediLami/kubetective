package kubernetes

import (
	"context"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/pager"

	"github.com/GlediLami/kubetective/internal/analyze"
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

// What a report says when the read of the queue or of KEDA failed.
const (
	lostQueue = "what the Job waits for in the queue. Its label only names the queue"
	lostPause = "whether KEDA scaled the workload to 0 on purpose. Check its ScaledObject before you scale it up"
)

// pausedJob adds who holds a suspended Job back: a queue or a controller. It adds
// nothing when nobody is named, because then a person may have done it.
func (c *run) pausedJob(ctx context.Context, job *batchv1.Job, facts map[string]any) {
	// https://kubernetes.io/docs/concepts/workloads/controllers/job/#delegation-of-managing-a-job-object-to-external-controller
	if by := deref(job.Spec.ManagedBy); by != "" && by != batchv1.JobControllerName {
		facts["managed_by"] = by
	}
	// A CronJob makes Jobs and never resumes one. Other controllers, such as the
	// one of a JobSet, do.
	if o := metav1.GetControllerOf(job); o != nil && o.Kind != "CronJob" {
		facts["held_by_kind"], facts["held_by"] = o.Kind, o.Name
		if gv, err := schema.ParseGroupVersion(o.APIVersion); err == nil {
			facts["held_by_group"] = gv.Group
		}
	}
	queue := job.Labels[kueueQueueLabel]
	if queue == "" {
		return
	}
	facts["queue"] = queue
	if w := c.kueueWorkload(ctx, job); w != nil {
		facts["queue_state"], facts["queue_reason"], facts["queue_message"] = queueState(w)
	}
}

// kueueWorkload finds the Workload that Kueue made for a Job, or nil. The label of
// the Job shows that Kueue is in use, so a refusal is always worth a note.
func (c *run) kueueWorkload(ctx context.Context, job *batchv1.Job) *unstructured.Unstructured {
	if c.dyn == nil {
		return nil
	}
	for _, v := range kueueVersions {
		list, err := c.dyn.Resource(kueueWorkloadGVR.GroupResource().WithVersion(v)).Namespace(job.Namespace).List(ctx, metav1.ListOptions{LabelSelector: kueueJobUIDLabel + "=" + string(job.UID)})
		if apierrors.IsNotFound(err) {
			continue // this version is not served
		}
		if err != nil {
			c.unreadFor(err, nameOf(kueueWorkloadGVR), job.Namespace, lostQueue, "")
			return nil
		}
		return newestWorkload(list.Items)
	}
	return nil
}

func newestWorkload(list []unstructured.Unstructured) *unstructured.Unstructured {
	var newest *unstructured.Unstructured
	for i := range list {
		w := &list[i]
		if status, _, _ := workloadCondition(w, "Finished"); status == "True" {
			continue
		}
		if newest == nil || newest.GetCreationTimestamp().Time.Before(w.GetCreationTimestamp().Time) {
			newest = w
		}
	}
	return newest
}

// InQueue reports whether a suspended Job waits for Kueue.
func InQueue(job *batchv1.Job) bool {
	return job.Spec.Suspend != nil && *job.Spec.Suspend && job.Labels[kueueQueueLabel] != ""
}

// NeverAdmitted returns those of the Jobs that their queue can never admit. The
// second result names what could not be read. Call it only with Jobs for which
// InQueue is true, because the read is refused where Kueue is not in use.
func NeverAdmitted(ctx context.Context, dyn dynamic.Interface, ns string, jobs []*batchv1.Job) (never []*batchv1.Job, unread string) {
	if dyn == nil || len(jobs) == 0 {
		return nil, ""
	}
	for _, v := range kueueVersions {
		byJob := map[string][]unstructured.Unstructured{}
		p := pager.New(func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			return dyn.Resource(kueueWorkloadGVR.GroupResource().WithVersion(v)).Namespace(ns).List(ctx, o)
		})
		err := p.EachListItem(ctx, metav1.ListOptions{}, func(obj runtime.Object) error {
			w := obj.(*unstructured.Unstructured)
			uid := w.GetLabels()[kueueJobUIDLabel]
			byJob[uid] = append(byJob[uid], *w)
			return nil
		})
		if apierrors.IsNotFound(err) {
			continue // this version is not served
		}
		if err != nil {
			return nil, nameOf(kueueWorkloadGVR)
		}
		for _, j := range jobs {
			if w := newestWorkload(byJob[string(j.UID)]); w != nil {
				if state, reason, message := queueState(w); analyze.NeverAdmitted(state, reason, message) != "" {
					never = append(never, j)
				}
			}
		}
		return never, ""
	}
	return nil, ""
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
	case analyze.NeverAdmitted("waiting", waitReason, waitMessage) != "": // also after an eviction
		return "waiting", waitReason, waitMessage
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
	idle             bool   // there is no work, and nobody paused it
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

// scaledObjectIdle is a ScaledObject that went to 0 because there is no work.
var scaledObjectIdle = zeroMarker{tool: "KEDA", idle: true, ends: "It scales it up again when one is active"}

// hasNoWork reports whether KEDA scaled the target of a ScaledObject to 0
// itself. Without idleReplicaCount the lowest count is minReplicaCount, which is
// 0 by default.
// https://keda.sh/docs/latest/reference/scaledobject-spec/
func hasNoWork(so *unstructured.Unstructured) bool {
	least, set, _ := unstructured.NestedInt64(so.Object, "spec", "idleReplicaCount")
	if !set {
		least, _, _ = unstructured.NestedInt64(so.Object, "spec", "minReplicaCount")
	}
	active, _, _ := workloadCondition(so, "Active")
	return least == 0 && active == "False" && so.GetAnnotations()["autoscaling.keda.sh/paused"] != "true"
}

func (m *zeroMarker) on(annotations map[string]string) bool {
	v, ok := annotations[m.annotation]
	return ok && (m.value == "" || v == m.value)
}

func (m *zeroMarker) record(payload map[string]any) {
	if m != nil {
		payload["scaled_down_by"], payload["scaled_down_until"] = m.tool, m.ends
		if m.idle {
			payload["scaled_down_idle"] = true
		}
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
	objects := c.scaledObjects(ctx, ns)
	for i := range objects {
		target, _, _ := unstructured.NestedString(objects[i].Object, "spec", "scaleTargetRef", "name")
		targetKind, _, _ := unstructured.NestedString(objects[i].Object, "spec", "scaleTargetRef", "kind")
		if targetKind == "" {
			targetKind = "Deployment" // the default of KEDA
		}
		if target != name || !strings.EqualFold(targetKind, kind) {
			continue
		}
		if scaledObjectMarker.on(objects[i].GetAnnotations()) {
			return &scaledObjectMarker
		}
		if hasNoWork(&objects[i]) {
			return &scaledObjectIdle
		}
	}
	return nil
}

// scaledObjects lists the ScaledObjects of a namespace. Discovery comes first,
// because without permission a cluster without KEDA answers 403 and not 404.
func (c *run) scaledObjects(ctx context.Context, ns string) []unstructured.Unstructured {
	if c.dyn == nil {
		return nil
	}
	if c.keda == nil {
		served := c.served(scaledObjectGVR)
		c.keda = &served
	}
	if !*c.keda {
		return nil
	}
	list, _ := c.customFor(ctx, scaledObjectGVR, ns, lostPause) // it notes a failure
	return list
}

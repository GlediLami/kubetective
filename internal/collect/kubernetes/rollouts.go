package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/collect/manifest"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// ownedWorkload is a StatefulSet or DaemonSet, which own their pods directly.
type ownedWorkload struct {
	uid types.UID
	obs []model.Observation
	err error
}

// ownedState reads a StatefulSet or DaemonSet once per collection: how far its
// rollout is, and what the last one changed.
func (c *run) ownedState(ctx context.Context, kind, ns, name string, w api.Window) ownedWorkload {
	key := kind + "/" + ns + "/" + name
	if o, ok := c.owned[key]; ok {
		return o
	}
	lower := strings.ToLower(kind)
	ref := model.SourceRef{System: "k8s", Query: fmt.Sprintf("GET /apis/apps/v1/namespaces/%s/%ss/%s", ns, lower, name)}
	res := model.ResourceRef{Kind: lower, Namespace: ns, Name: name}
	var out ownedWorkload
	var created metav1.Time
	payload := map[string]any{}
	if kind == "StatefulSet" {
		o, err := c.client.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
		if out.err = err; err == nil {
			desired := int32(1)
			if o.Spec.Replicas != nil {
				desired = *o.Spec.Replicas
			}
			out.uid, created = o.UID, o.CreationTimestamp
			payload["desired_replicas"], payload["replicas"] = desired, o.Status.Replicas
			if o.Status.UpdateRevision != "" && o.Status.UpdateRevision != o.Status.CurrentRevision {
				payload["rollout_pending"], payload["updated_replicas"] = true, o.Status.UpdatedReplicas
				payload["strategy"] = string(o.Spec.UpdateStrategy.Type)
				payload["ordered"] = o.Spec.PodManagementPolicy != appsv1.ParallelPodManagement
				if r := o.Spec.UpdateStrategy.RollingUpdate; r != nil && r.Partition != nil && *r.Partition > 0 {
					payload["partition"] = *r.Partition
				}
			}
		}
	} else {
		o, err := c.client.AppsV1().DaemonSets(ns).Get(ctx, name, metav1.GetOptions{})
		if out.err = err; err == nil {
			out.uid, created = o.UID, o.CreationTimestamp
			payload["desired_replicas"], payload["replicas"] = o.Status.DesiredNumberScheduled, o.Status.CurrentNumberScheduled
			if o.Status.UpdatedNumberScheduled < o.Status.DesiredNumberScheduled && o.Status.ObservedGeneration >= o.Generation {
				payload["rollout_pending"], payload["updated_replicas"] = true, o.Status.UpdatedNumberScheduled
				payload["strategy"] = string(o.Spec.UpdateStrategy.Type)
			}
		}
	}
	if out.err == nil {
		payload["age_seconds"] = secondsSince(created.Time, c.now)
		out.obs = append(out.obs, collect.NewObservation("workload.state", ref, created.Time, res, payload, 1.0))
		out.obs = append(out.obs, c.revisionObservations(ctx, out.uid, kind, res, w)...)
	}
	c.owned[key] = out
	return out
}

// revisionObservations says what the last rollout of a StatefulSet or DaemonSet
// changed. Their old pod templates are kept in ControllerRevisions.
func (c *run) revisionObservations(ctx context.Context, uid types.UID, kind string, res model.ResourceRef, w api.Window) []model.Observation {
	list, err := c.client.AppsV1().ControllerRevisions(res.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil
	}
	var cur, prev *appsv1.ControllerRevision
	for i := range list.Items {
		r := &list.Items[i]
		switch {
		case !ownedBy(r.OwnerReferences, kind, uid):
		case cur == nil || r.Revision > cur.Revision:
			cur, prev = r, cur
		case prev == nil || r.Revision > prev.Revision:
			prev = r
		}
	}
	// A rollback reuses the old revision object, as with ReplicaSets.
	if cur == nil || prev == nil || cur.CreationTimestamp.Before(&prev.CreationTimestamp) || !w.Contains(cur.CreationTimestamp.Time) {
		return nil
	}
	a, okA := revisionTemplate(prev)
	b, okB := revisionTemplate(cur)
	if !okA || !okB {
		return nil
	}
	diff := manifest.TemplateDiff(a, b)
	if len(diff) == 0 {
		return nil
	}
	return []model.Observation{collect.NewObservation("rollout.changed", model.SourceRef{System: "k8s", Query: "list controllerrevisions"}, cur.CreationTimestamp.Time, res,
		map[string]any{"revision": cur.Revision, "previous_revision": prev.Revision, "changes": diff}, 1.0)}
}

func revisionTemplate(r *appsv1.ControllerRevision) (*corev1.PodTemplateSpec, bool) {
	var d struct {
		Spec struct {
			Template corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	}
	err := json.Unmarshal(r.Data.Raw, &d)
	return &d.Spec.Template, err == nil
}

// pausedChanges returns what a paused Deployment holds back: the difference
// between its pod template and the newest ReplicaSet.
func (c *run) pausedChanges(ctx context.Context, dep *appsv1.Deployment) []map[string]any {
	sets, err := c.replicaSetsOf(ctx, dep)
	if err != nil {
		return nil
	}
	var cur *appsv1.ReplicaSet
	for _, rs := range sets {
		if cur == nil || revision(rs) > revision(cur) {
			cur = rs
		}
	}
	if cur == nil {
		return nil
	}
	return manifest.TemplateDiff(&cur.Spec.Template, &dep.Spec.Template)
}

// deploymentState is deploymentStateObservation plus what a pause holds back.
func (c *run) deploymentState(ctx context.Context, dep *appsv1.Deployment, res model.ResourceRef, ref model.SourceRef) model.Observation {
	o := deploymentStateObservation(dep, res, ref, c.now)
	if !dep.Spec.Paused {
		return o
	}
	o.Payload["paused"] = true
	if diff := c.pausedChanges(ctx, dep); len(diff) > 0 {
		o.Payload["changes"] = diff
	}
	return collect.NewObservation(o.Kind, ref, o.Timestamp, res, o.Payload, 1.0)
}

// scaledToZero names the workload behind a selector that has no pods because it
// is scaled to 0, or "".
func (c *run) scaledToZero(ctx context.Context, ns string, selector map[string]string) string {
	if len(selector) == 0 {
		return ""
	}
	if deps, err := c.client.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{Limit: podListCap}); err == nil {
		for i := range deps.Items {
			if d := &deps.Items[i]; d.Spec.Replicas != nil && *d.Spec.Replicas == 0 && labelsMatch(selector, d.Spec.Template.Labels) {
				return "deployment/" + d.Name
			}
		}
	}
	if sets, err := c.client.AppsV1().StatefulSets(ns).List(ctx, metav1.ListOptions{Limit: podListCap}); err == nil {
		for i := range sets.Items {
			if s := &sets.Items[i]; s.Spec.Replicas != nil && *s.Spec.Replicas == 0 && labelsMatch(selector, s.Spec.Template.Labels) {
				return "statefulset/" + s.Name
			}
		}
	}
	return ""
}

// apiGroupRE finds "legacy.example.com/v1" in the condition of a namespace.
var apiGroupRE = regexp.MustCompile(`\b([a-z0-9-]+(?:\.[a-z0-9-]+)+)/(v[0-9][a-z0-9]*)`)

// brokenAPIService returns the APIService that a discovery error names, and why
// it does not work.
func (c *run) brokenAPIService(ctx context.Context, message string) (name, why string) {
	for _, g := range apiGroupRE.FindAllStringSubmatch(message, -1) {
		name = g[2] + "." + g[1]
		if c.dyn == nil {
			return name, ""
		}
		u, err := c.dyn.Resource(apiServiceGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return name, ""
		}
		conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
		for _, x := range conds {
			if m, _ := x.(map[string]any); m["type"] == "Available" && m["status"] != "True" {
				why, _ = m["message"].(string)
				return name, why
			}
		}
	}
	return name, ""
}

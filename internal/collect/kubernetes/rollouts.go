package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/GlediLami/kubetective/internal/analyze"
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
			c.noteOwner(lower, ns, name, o.ObjectMeta)
			payload["desired_replicas"], payload["replicas"] = desired, o.Status.Replicas
			if o.Spec.UpdateStrategy.Type == appsv1.OnDeleteStatefulSetStrategyType {
				payload["on_delete"] = true
			}
			if StatefulSetReady(o) {
				payload["all_ready"] = true
			}
			if NoneWanted(o) {
				payload["none_wanted"] = true
			}
			if desired == 0 {
				c.onPurpose(ctx, lower, ns, name, o.Annotations).record(payload)
			}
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
			c.noteOwner(lower, ns, name, o.ObjectMeta)
			payload["desired_replicas"], payload["replicas"] = o.Status.DesiredNumberScheduled, o.Status.CurrentNumberScheduled
			if DaemonSetReady(o) {
				payload["all_ready"] = true
			}
			if NoneWanted(o) {
				payload["none_wanted"] = true
			}
			if o.Spec.UpdateStrategy.Type == appsv1.OnDeleteDaemonSetStrategyType {
				payload["on_delete"] = true
			}
			if o.Status.UpdatedNumberScheduled < o.Status.DesiredNumberScheduled && o.Status.ObservedGeneration >= o.Generation {
				payload["rollout_pending"], payload["updated_replicas"] = true, o.Status.UpdatedNumberScheduled
				payload["strategy"] = string(o.Spec.UpdateStrategy.Type)
			}
		}
	}
	if out.err == nil {
		payload["age_seconds"] = secondsSince(created.Time, c.now)
		if cur, _ := c.newestRevisions(ctx, out.uid, kind, res); cur != nil {
			recordVersion(payload, cur.CreationTimestamp, strings.TrimPrefix(cur.Name, name+"-"))
		}
		out.obs = append(out.obs, collect.NewObservation("workload.state", ref, created.Time, res, payload, 1.0))
		out.obs = append(out.obs, c.revisionObservations(ctx, out.uid, kind, res, w)...)
	}
	c.owned[key] = out
	return out
}

// revisionObservations says what the last rollout of a StatefulSet or DaemonSet
// changed. Their old pod templates are kept in ControllerRevisions.
func (c *run) revisionObservations(ctx context.Context, uid types.UID, kind string, res model.ResourceRef, w api.Window) []model.Observation {
	cur, prev := c.newestRevisions(ctx, uid, kind, res)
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
	payload := map[string]any{"revision": cur.Revision, "previous_revision": prev.Revision, "revision_hash": strings.TrimPrefix(cur.Name, res.Name+"-"), "changes": diff}
	c.recordFailing(ctx, payload, uid, strings.TrimPrefix(prev.Name, res.Name+"-"), res.Namespace, cur.CreationTimestamp.Time)
	return []model.Observation{collect.NewObservation("rollout.changed", model.SourceRef{System: "k8s", Query: "list controllerrevisions"}, cur.CreationTimestamp.Time, res, payload, 1.0)}
}

// recordFailing notes what is wrong with a pod of the version before the rollout.
// It is asked here because an investigation of one pod sees no other pod.
func (c *run) recordFailing(ctx context.Context, payload map[string]any, owner types.UID, hash, ns string, rollout time.Time) {
	pods, _ := c.podsInNamespace(ctx, ns) // a refusal is noted there
	for i := range pods {
		p := &pods[i]
		if RevisionHash(p) != hash || !slices.ContainsFunc(p.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == owner }) {
			continue
		}
		why := PodProblem(p)
		if why == "Pending" || why == "NotReady" && !unreadySince(p, rollout) {
			continue // moved or shut down by the rollout itself
		}
		if why != "" {
			payload["previous_failing"] = why
			return
		}
	}
}

func unreadySince(p *corev1.Pod, t time.Time) bool {
	for _, cond := range p.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status != corev1.ConditionTrue && cond.LastTransitionTime.Time.Before(t)
		}
	}
	return false
}

// newestRevisions returns the current ControllerRevision and the one before it.
func (c *run) newestRevisions(ctx context.Context, uid types.UID, kind string, res model.ResourceRef) (cur, prev *appsv1.ControllerRevision) {
	revisions, ok := c.revisions[res.Namespace]
	if !ok {
		if list, err := c.client.AppsV1().ControllerRevisions(res.Namespace).List(ctx, metav1.ListOptions{}); err == nil {
			revisions = list.Items
		} else {
			c.unreadFor(err, "controllerrevisions", res.Namespace, lost("controllerrevisions"), needTrouble)
		}
		c.revisions[res.Namespace] = revisions
	}
	for i := range revisions {
		r := &revisions[i]
		switch {
		case !ownedBy(r.OwnerReferences, kind, uid):
		case cur == nil || r.Revision > cur.Revision:
			cur, prev = r, cur
		case prev == nil || r.Revision > prev.Revision:
			prev = r
		}
	}
	return cur, prev
}

// recordVersion notes when the current version of a workload was made. A new pod
// is no proof of a change: a drain and a scale-up make one too. A rollback uses
// an old version again, and then the time is old.
func recordVersion(payload map[string]any, created metav1.Time, hash string) {
	payload["version_created"], payload["revision_hash"] = created.UTC().Format(time.RFC3339), hash
}

// RevisionHash tells which version of its workload a pod is.
func RevisionHash(pod *corev1.Pod) string {
	if h := pod.Labels["pod-template-hash"]; h != "" {
		return h
	}
	h := pod.Labels["controller-revision-hash"]
	for _, o := range pod.OwnerReferences {
		h = strings.TrimPrefix(h, o.Name+"-") // a StatefulSet puts its name in front
	}
	return h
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

// newestSet returns the ReplicaSet of the current version.
func (c *run) newestSet(ctx context.Context, dep *appsv1.Deployment) *appsv1.ReplicaSet {
	sets, _ := c.replicaSetsOf(ctx, dep) // a refusal is noted there
	var cur *appsv1.ReplicaSet
	for _, rs := range sets {
		if cur == nil || revision(rs) > revision(cur) {
			cur = rs
		}
	}
	return cur
}

// pausedChanges returns what a paused Deployment holds back: the difference
// between its pod template and the newest ReplicaSet.
func (c *run) pausedChanges(ctx context.Context, dep *appsv1.Deployment) []map[string]any {
	cur := c.newestSet(ctx, dep)
	if cur == nil {
		return nil
	}
	return manifest.TemplateDiff(&cur.Spec.Template, &dep.Spec.Template)
}

// deploymentState is deploymentStateObservation plus the age of the version, what
// a pause holds back, and who scaled it to 0.
func (c *run) deploymentState(ctx context.Context, dep *appsv1.Deployment, res model.ResourceRef, ref model.SourceRef) model.Observation {
	o := deploymentStateObservation(dep, res, ref, c.now)
	if analyze.ReplicaFailure(o) != nil {
		if l := unsetResources(&dep.Spec.Template); len(l) > 0 {
			o.Payload["unset_resources"] = l
		}
	}
	zero := dep.Spec.Replicas != nil && *dep.Spec.Replicas == 0
	if rs := c.newestSet(ctx, dep); rs != nil {
		recordVersion(o.Payload, rs.CreationTimestamp, strings.TrimPrefix(rs.Name, dep.Name+"-"))
	}
	if list, ok := c.earlierRevisions(ctx, dep); ok {
		o.Payload["revisions"] = list
	}
	if zero {
		c.onPurpose(ctx, "deployment", dep.Namespace, dep.Name, dep.Annotations).record(o.Payload)
	}
	if dep.Spec.Paused {
		o.Payload["paused"] = true
		if diff := c.pausedChanges(ctx, dep); len(diff) > 0 {
			o.Payload["changes"] = diff
		}
	}
	return collect.NewObservation(o.Kind, ref, o.Timestamp, res, o.Payload, 1.0)
}

// maxRevisions bounds how many earlier revisions a record lists.
const maxRevisions = 10

// earlierRevisions says what is known about the versions a rollback could go to:
// ready pods, failing pods, and which settings differ from the current version.
// No value of a setting is recorded. It is false when they could not be read.
func (c *run) earlierRevisions(ctx context.Context, dep *appsv1.Deployment) ([]map[string]any, bool) {
	sets, err := c.replicaSetsOf(ctx, dep)
	cur := c.newestSet(ctx, dep)
	if err != nil || cur == nil {
		return nil, false
	}
	sets = slices.Clone(sets)
	slices.SortFunc(sets, func(a, b *appsv1.ReplicaSet) int { return revision(b) - revision(a) })
	out := []map[string]any{}
	for _, rs := range sets {
		if rs.UID == cur.UID || revision(rs) == 0 || len(out) == maxRevisions {
			continue
		}
		diff := []map[string]any{}
		for _, d := range manifest.TemplateDiff(&rs.Spec.Template, &cur.Spec.Template) {
			diff = append(diff, map[string]any{"container": d["container"], "field": d["field"]})
		}
		r := map[string]any{"revision": revision(rs), "ready_pods": rs.Status.ReadyReplicas, "changes": diff}
		if rs.Status.Replicas > 0 && rs.Status.ReadyReplicas == 0 {
			found := map[string]any{}
			c.recordFailing(ctx, found, rs.UID, rs.Labels["pod-template-hash"], dep.Namespace, cur.CreationTimestamp.Time)
			if why := found["previous_failing"]; why != nil {
				r["failing"] = why
			}
		}
		out = append(out, r)
	}
	return out, true
}

// scaledToZero adds the workload behind a selector that has no pods because it
// is scaled to 0, and who did that when it is known.
func (c *run) scaledToZero(ctx context.Context, ns string, selector map[string]string, payload map[string]any) {
	if len(selector) == 0 {
		return
	}
	list, ok := c.sizes[ns]
	if !ok {
		complete := true
		if deps, err := c.client.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{Limit: podListCap}); err == nil {
			for i := range deps.Items {
				d := &deps.Items[i]
				list = append(list, workloadSize{"deployment", d.Name, d.Spec.Template.Labels, d.Annotations, d.Spec.Replicas != nil && *d.Spec.Replicas == 0})
			}
		} else {
			c.unread(err, "deployments", ns)
			complete = false
		}
		if sets, err := c.client.AppsV1().StatefulSets(ns).List(ctx, metav1.ListOptions{Limit: podListCap}); err == nil {
			for i := range sets.Items {
				s := &sets.Items[i]
				list = append(list, workloadSize{"statefulset", s.Name, s.Spec.Template.Labels, s.Annotations, s.Spec.Replicas != nil && *s.Spec.Replicas == 0})
			}
		} else {
			c.unread(err, "statefulsets", ns)
			complete = false
		}
		if !complete {
			list = nil // the other kind may be the one that should have pods
		}
		c.sizes[ns] = list
	}
	var found *workloadSize
	for i := range list {
		w := &list[i]
		if !labelsMatch(selector, w.labels) {
			continue
		}
		if !w.zero {
			return // another one should have pods (blue and green)
		}
		if found == nil {
			found = w
		}
	}
	if found != nil {
		payload["scaled_to_zero"] = found.kind + "/" + found.name
		c.onPurpose(ctx, found.kind, ns, found.name, found.annotations).record(payload)
	}
}

type workloadSize struct {
	kind, name          string
	labels, annotations map[string]string
	zero                bool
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
			c.unread(err, "apiservices", "")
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

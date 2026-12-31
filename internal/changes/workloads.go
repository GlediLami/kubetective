package changes

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect/manifest"
	"github.com/GlediLami/kubetective/internal/model"
)

const (
	// rolloutSlack is how far the edit of a workload and its new version are apart.
	rolloutSlack = 15 * time.Second
	// rolloutScaling is how long the scale events of a rollout are no news.
	rolloutScaling = 10 * time.Minute
)

// workloads are the objects of a kind that are there.
type workloads struct {
	seen     map[string]bool // namespace/name
	complete bool            // everything was read, so a missing name is gone
	objects  map[string]*metav1.ObjectMeta
	progress map[string]progress // of Deployments
}

func key(ns, name string) string { return ns + "/" + name }

func newWorkloads() *workloads {
	return &workloads{seen: map[string]bool{}, objects: map[string]*metav1.ObjectMeta{}, progress: map[string]progress{}}
}

// put keeps the metadata when the object changed in the window. The rest of a large
// cluster is only a name.
func (w *workloads) put(r *run, m *metav1.ObjectMeta) {
	w.seen[key(m.Namespace, m.Name)] = true
	if r.in(m.CreationTimestamp.Time) || slices.ContainsFunc(edits(m), func(f metav1.ManagedFieldsEntry) bool { return r.in(f.Time.Time) }) {
		w.objects[key(m.Namespace, m.Name)] = m
	}
}

func (r *run) deployments(ctx context.Context) (*workloads, error) {
	w := newWorkloads()
	var err error
	w.complete, err = r.each(ctx, "deployments", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.AppsV1().Deployments(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) {
		d := o.(*appsv1.Deployment)
		w.put(r, d.ObjectMeta.DeepCopy())
		w.progress[key(d.Namespace, d.Name)] = progressOf(d)
	})
	return w, err
}

func lastWrite(o metav1.Object) time.Time {
	var last time.Time
	for _, f := range o.GetManagedFields() {
		if f.Time != nil && f.Subresource != "status" && f.Time.After(last) {
			last = f.Time.Time
		}
	}
	return last
}

func diffText(a, b *corev1.PodTemplateSpec) string {
	if a == nil || b == nil {
		return ""
	}
	diff := manifest.TemplateDiff(a, b)
	if len(diff) == 0 {
		return ""
	}
	return analyze.ChangeText(model.Observation{Payload: map[string]any{"changes": diff}})
}

// rollouts lists the new versions of Deployments, the ones that went back to an
// old version, and the edits without a new version.
func (r *run) rollouts(ctx context.Context, deps *workloads, ev *events) {
	all := map[string]*history{}
	r.eachOr(ctx, "replicasets", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.AppsV1().ReplicaSets(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) {
		rs := o.(*appsv1.ReplicaSet)
		owner := metav1.GetControllerOf(rs)
		if owner == nil || owner.Kind != "Deployment" {
			return
		}
		n, _ := strconv.ParseInt(rs.Annotations["deployment.kubernetes.io/revision"], 10, 64)
		k := key(rs.Namespace, owner.Name)
		if all[k] == nil {
			all[k] = &history{}
		}
		all[k].put(r, version{name: rs.Name, created: rs.CreationTimestamp.Time, written: lastWrite(rs), revision: n, replicas: ptr.Deref(rs.Spec.Replicas, 0), template: rs.Spec.Template.DeepCopy()})
	})
	for k := range ev.scaled {
		if all[k] == nil {
			all[k] = &history{}
		}
	}
	told := map[string][]time.Time{}
	for k, h := range all {
		object, m := "deployment/"+k, deps.objects[k]
		rolled := append(r.versions(object, h, m), r.wentBack(object, h, ev.scaled[k])...)
		told[k] = append(rolled, r.scaling(k, h, m, deps.progress[k], rolled, ev)...)
	}
	for k, m := range deps.objects {
		r.created("deployment", m)
		r.edited(KindWorkload, "deployment", m, told[k]...)
	}
	ev.there["deployment"] = deps
}

func (r *run) created(kind string, m *metav1.ObjectMeta) {
	r.add(Change{At: m.CreationTimestamp.Time, Kind: KindWorkload, Object: ref(kind, m), Text: "created", By: creator(m), Source: FromCreation})
}

// revisions lists the new versions of StatefulSets and DaemonSets.
func (r *run) revisions(ctx context.Context, ev *events) {
	sets := map[string]*workloads{"statefulset": newWorkloads(), "daemonset": newWorkloads()}
	sets["statefulset"].complete = r.eachOr(ctx, "statefulsets", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.AppsV1().StatefulSets(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) { sets["statefulset"].put(r, o.(*appsv1.StatefulSet).ObjectMeta.DeepCopy()) })
	sets["daemonset"].complete = r.eachOr(ctx, "daemonsets", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.AppsV1().DaemonSets(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) { sets["daemonset"].put(r, o.(*appsv1.DaemonSet).ObjectMeta.DeepCopy()) })
	all := map[string]*history{}
	r.eachOr(ctx, "controllerrevisions", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.AppsV1().ControllerRevisions(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) {
		cr := o.(*appsv1.ControllerRevision)
		owner := metav1.GetControllerOf(cr)
		if owner == nil || sets[strings.ToLower(owner.Kind)] == nil {
			return
		}
		k := strings.ToLower(owner.Kind) + "/" + key(cr.Namespace, owner.Name)
		if all[k] == nil {
			all[k] = &history{}
		}
		all[k].put(r, version{name: cr.Name, created: cr.CreationTimestamp.Time, written: lastWrite(cr), revision: cr.Revision, template: templateOf(cr)})
	})
	for kind, w := range sets {
		for k, m := range w.objects {
			var told []time.Time
			if h := all[kind+"/"+k]; h != nil {
				told = append(r.versions(kind+"/"+k, h, m), r.revised(kind+"/"+k, h, m)...)
				delete(all, kind+"/"+k)
			}
			r.created(kind, m)
			r.edited(KindWorkload, kind, m, told...)
		}
		ev.there[kind] = w
	}
	for object, h := range all {
		r.versions(object, h, nil)
		r.revised(object, h, nil)
	}
}

// templateOf reads the pod template that a revision stores as a patch.
func templateOf(cr *appsv1.ControllerRevision) *corev1.PodTemplateSpec {
	var d struct {
		Spec struct {
			Template corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	}
	if json.Unmarshal(cr.Data.Raw, &d) != nil {
		return nil
	}
	return &d.Spec.Template
}

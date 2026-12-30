package changes

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect/manifest"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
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
}

func key(ns, name string) string { return ns + "/" + name }

func newWorkloads() *workloads {
	return &workloads{seen: map[string]bool{}, objects: map[string]*metav1.ObjectMeta{}}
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
	}, func(o runtime.Object) { w.put(r, o.(*appsv1.Deployment).ObjectMeta.DeepCopy()) })
	return w, err
}

// version is a ReplicaSet or a ControllerRevision.
type version struct {
	name     string
	created  time.Time
	written  time.Time // the last write to the object, if it says one
	revision int64
	template *corev1.PodTemplateSpec
}

// history keeps of each workload the versions of the window, the last one before
// it, and the one with the highest number.
type history struct {
	fresh          []version
	before, newest *version
	second         *version // the highest number below newest
}

func (h *history) put(r *run, v version) {
	switch {
	case r.in(v.created):
		h.fresh = append(h.fresh, v)
	case v.created.Before(r.from) && (h.before == nil || v.created.After(h.before.created)):
		h.before = &v
	}
	switch {
	case h.newest == nil || v.revision > h.newest.revision:
		h.newest, h.second = &v, h.newest
	case h.second == nil || v.revision > h.second.revision:
		h.second = &v
	}
}

// again reports a rollback: the version in use is older than one with a lower
// number. A rollback takes the old object and gives it a new number.
func (h *history) again() bool {
	return h.newest != nil && h.second != nil && h.newest.created.Before(h.second.created)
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

// versions adds the rollouts of a workload, and returns the time of the last one.
func (r *run) versions(object string, h *history, meta *metav1.ObjectMeta) time.Time {
	slices.SortFunc(h.fresh, func(a, b version) int { return a.created.Compare(b.created) })
	var last time.Time
	prev := h.before
	for i := range h.fresh {
		v := &h.fresh[i]
		c := Change{At: v.created, Kind: KindRollout, Object: object, Source: FromCreation}
		c.Text = fmt.Sprintf("new version, revision %d", v.revision)
		if h.again() && v.name == h.newest.name {
			c.Text = "new version, which was used again later" // the number is from then
		}
		switch {
		case prev != nil:
			if s := diffText(prev.template, v.template); s != "" {
				c.Text += ": " + s
			} else {
				c.Text += ", and the compared fields are the same as in the version before"
			}
		case meta != nil && v.created.Sub(meta.CreationTimestamp.Time).Abs() < rolloutSlack:
			// The first version is the creation, which has its own line.
			prev = v
			continue
		default:
			c.Text += ", and the version before is gone, so what changed is not known"
		}
		if meta != nil {
			c.By = editor(meta, v.created)
		}
		r.add(c)
		prev, last = v, v.created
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

// editor is the manager that edited the object right before a rollout or a scale
// event.
func editor(o metav1.Object, at time.Time) string {
	name := ""
	for _, f := range edits(o) {
		if d := at.Sub(f.Time.Time); d.Abs() < rolloutSlack {
			if name != "" && name != f.Manager {
				return ""
			}
			name = f.Manager
		}
	}
	return name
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
		all[k].put(r, version{name: rs.Name, created: rs.CreationTimestamp.Time, written: lastWrite(rs), revision: n, template: rs.Spec.Template.DeepCopy()})
	})
	ev.rolled = map[string][]time.Time{}
	for k, h := range all {
		ev.rolled[k] = []time.Time{}
		r.versions("deployment/"+k, h, deps.objects[k])
		for _, v := range h.fresh {
			ev.rolled[k] = append(ev.rolled[k], v.created)
		}
		if at := r.wentBack("deployment/"+k, h, ev.scaled[k]); !at.IsZero() {
			ev.rolled[k] = append(ev.rolled[k], at)
		}
	}
	for k, m := range deps.objects {
		known := slices.Clone(ev.rolled[k])
		for _, s := range ev.scaled[k] {
			known = append(known, s.at)
		}
		r.created("deployment", m)
		r.edited(KindWorkload, "deployment", m, known...)
	}
}

func (r *run) created(kind string, m *metav1.ObjectMeta) {
	r.add(Change{At: m.CreationTimestamp.Time, Kind: KindWorkload, Object: ref(kind, m), Text: "created", By: creator(m), Source: FromCreation})
}

// wentBack finds a rollback. It takes an old ReplicaSet again, which keeps its
// creation time, so only the scale event tells when.
func (r *run) wentBack(object string, h *history, scaled []scaling) time.Time {
	if !h.again() {
		return time.Time{}
	}
	for _, s := range scaled {
		if s.set != h.newest.name || !s.up || s.from > 0 || !s.at.After(h.second.created) {
			continue
		}
		r.add(Change{At: s.at, Kind: KindRollout, Object: object, Text: h.wentBack(), Source: FromEvent})
		return s.at
	}
	// The controller writes to the ReplicaSet at every scaling, so its last write
	// is only the latest time that is possible.
	r.undated(object, h)
	return time.Time{}
}

func (h *history) wentBack() string {
	text := fmt.Sprintf("went back to an older version, now revision %d", h.newest.revision)
	if d := diffText(h.second.template, h.newest.template); d != "" {
		text += ": " + d
	}
	return text
}

// undated names a rollback that can be in the window, and whose time is not known.
func (r *run) undated(object string, h *history) {
	after, before := h.second.created.UTC(), h.newest.written.UTC()
	if after.After(r.to) || before.After(after) && before.Before(r.from) {
		return
	}
	u := Undated{Object: object, Text: short(redact.Scrub(h.wentBack())), After: &after}
	if before.After(after) {
		u.Before = &before
	}
	r.res.Undated = append(r.res.Undated, u)
}

// reused is wentBack for a ControllerRevision. Its controller writes to it only to
// give it the new number, or to adopt it.
func (r *run) reused(object string, h *history, meta *metav1.ObjectMeta) time.Time {
	if !h.again() {
		return time.Time{}
	}
	at := h.newest.written
	if !r.in(at) || !at.After(h.second.created) {
		r.undated(object, h)
		return time.Time{}
	}
	c := Change{At: at, Kind: KindRollout, Object: object, Source: FromManager, Hint: true,
		Text: h.wentBack() + ". The time is that of the last write to this version, so it was then or before"}
	if meta != nil {
		c.By = editor(meta, at)
	}
	r.add(c)
	return at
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
			var last, back time.Time
			if h := all[kind+"/"+k]; h != nil {
				last, back = r.versions(kind+"/"+k, h, m), r.reused(kind+"/"+k, h, m)
				delete(all, kind+"/"+k)
			}
			r.created(kind, m)
			r.edited(KindWorkload, kind, m, last, back)
		}
		ev.there[kind] = w
	}
	for object, h := range all {
		r.versions(object, h, nil)
		r.reused(object, h, nil)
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

// scaling is one event of a Deployment about its ReplicaSet.
type scaling struct {
	at       time.Time
	set      string
	up       bool
	from, to int // from is -1 when the event does not say it
}

// Since Kubernetes 1.27 the message has both numbers.
var scaledRE = regexp.MustCompile(`^Scaled (up|down) replica set (\S+)(?: from (\d+))? to (\d+)`)

func scalingOf(e *corev1.Event) (scaling, bool) {
	g := scaledRE.FindStringSubmatch(e.Message)
	if g == nil {
		return scaling{}, false
	}
	s := scaling{at: eventTime(e), set: g[2], up: g[1] == "up", from: -1}
	if g[3] != "" {
		s.from, _ = strconv.Atoi(g[3])
	}
	s.to, _ = strconv.Atoi(g[4])
	return s, true
}

// scaling lists what the autoscalers did, and changes of the replicas by others.
func (r *run) scaling(ctx context.Context, deps *workloads, ev *events) {
	auto := map[string]bool{}
	hpas := newWorkloads()
	hpas.complete = r.eachOr(ctx, "horizontalpodautoscalers", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.AutoscalingV2().HorizontalPodAutoscalers(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) {
		h := o.(*autoscalingv2.HorizontalPodAutoscaler)
		k := key(h.Namespace, h.Name)
		hpas.seen[k] = true
		auto[strings.ToLower(h.Spec.ScaleTargetRef.Kind)+"/"+key(h.Namespace, h.Spec.ScaleTargetRef.Name)] = true
		target := strings.ToLower(h.Spec.ScaleTargetRef.Kind) + "/" + h.Spec.ScaleTargetRef.Name
		known := false
		for _, e := range ev.rescaled[k] {
			r.add(Change{At: eventTime(e), Kind: KindScale, Object: ref("hpa", h), Text: "scaled " + target + ": " + e.Message, Source: FromEvent})
			known = known || h.Status.LastScaleTime != nil && eventTime(e).Sub(h.Status.LastScaleTime.Time).Abs() < rolloutSlack
		}
		if t := h.Status.LastScaleTime; t != nil && !known {
			r.add(Change{At: t.Time, Kind: KindScale, Object: ref("hpa", h), Text: fmt.Sprintf("scaled %s, which has %d replicas now", target, h.Status.CurrentReplicas), Source: FromStatus})
		}
		r.object(KindScale, "hpa", h, fmt.Sprintf("scales %s up to %d replicas", target, h.Spec.MaxReplicas))
	})
	ev.there["horizontalpodautoscaler"] = hpas
	for k, list := range ev.scaled {
		if auto["deployment/"+k] {
			continue
		}
		for _, s := range list {
			if slices.ContainsFunc(ev.rolled[k], func(t time.Time) bool { d := s.at.Sub(t); return d > -rolloutSlack && d < rolloutScaling }) {
				continue
			}
			text := fmt.Sprintf("scaled to %d replicas", s.to)
			if s.from >= 0 {
				text = fmt.Sprintf("scaled from %d to %d replicas", s.from, s.to)
			}
			c := Change{At: s.at, Kind: KindScale, Object: "deployment/" + k, Text: text, Source: FromEvent}
			if m := deps.objects[k]; m != nil {
				c.By = editor(m, s.at)
			}
			r.add(c)
		}
	}
	ev.there["deployment"] = deps
}

package changes

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// scaling is one event of a Deployment about one of its ReplicaSets. During a
// rollout its numbers are not those of the Deployment.
type scaling struct {
	at       time.Time
	set      string
	up       bool
	from, to int // from is -1 when the event does not say it
}

// Since Kubernetes 1.27 the message has both numbers.
var scaledRE = regexp.MustCompile(`^Scaled (up|down) replica set (\S+)(?: from (\d+))? to (\d+)`)

func scalingOf(message string, at time.Time) (scaling, bool) {
	g := scaledRE.FindStringSubmatch(message)
	if g == nil {
		return scaling{}, false
	}
	s := scaling{at: at, set: g[2], up: g[1] == "up", from: -1}
	if g[3] != "" {
		s.from, _ = strconv.Atoi(g[3])
	}
	s.to, _ = strconv.Atoi(g[4])
	return s, true
}

// progress is what a Deployment says about its last rollout.
type progress struct {
	known bool
	at    time.Time // the last step
	done  time.Time // zero while it goes on
	// recreate is set when the old pods go before the new version is made.
	recreate bool
}

func progressOf(d *appsv1.Deployment) progress {
	p := lastRollout(d)
	p.recreate = d.Spec.Strategy.Type == appsv1.RecreateDeploymentStrategyType
	return p
}

func lastRollout(d *appsv1.Deployment) progress {
	for _, c := range d.Status.Conditions {
		if c.Type != appsv1.DeploymentProgressing {
			continue
		}
		// This time stays when somebody scales the Deployment later.
		if c.Reason == "NewReplicaSetAvailable" && !c.LastUpdateTime.IsZero() {
			return progress{known: true, at: c.LastUpdateTime.Time, done: c.LastUpdateTime.Time}
		}
		return progress{at: c.LastUpdateTime.Time, known: c.Reason == "ReplicaSetUpdated" || c.Reason == "NewReplicaSetCreated" || c.Reason == "FoundNewReplicaSet" || c.Reason == "ProgressDeadlineExceeded"}
	}
	return progress{}
}

type meaning int

const (
	partOfRollout meaning = iota
	nearRollout           // soon after one, and nothing says that it still went on
	ofDeployment
	unclear
)

// means tells whether an event is about the size of the whole Deployment. That is
// so only when no other ReplicaSet had pods at that time.
func (h *history) means(s scaling, all []scaling, holes []lost, rolled []time.Time, p progress) (meaning, *version) {
	h.sort()
	var set *version // the one of the event
	var began *version
	for i := range h.all {
		v := &h.all[i]
		if v.name == s.set {
			set = v
		}
		if !v.created.After(s.at) {
			began = v
		}
	}
	if set == nil {
		if began != nil {
			return partOfRollout, began // an old one that was cleaned up
		}
		return unclear, nil
	}
	for _, u := range h.rollbacks() {
		// A rollback scales the version down that ran before it.
		if u.fits(s.at) && (u.v == set || !s.up || slices.ContainsFunc(rolled, func(t time.Time) bool { return u.fits(t) && !t.After(s.at) })) {
			began = u.v
		}
	}
	if began != set {
		return partOfRollout, began
	}
	var end time.Time // of the time in which this one is the newest
	var next *version
	for i := range h.all {
		if v := &h.all[i]; v.created.After(s.at) && (next == nil || v.created.Before(end)) {
			next, end = v, v.created
		}
	}
	if slices.ContainsFunc(all, func(o scaling) bool {
		return o.set != s.set && !o.at.Before(s.at) && (end.IsZero() || o.at.Before(end))
	}) {
		return partOfRollout, began
	}
	if p.recreate && !end.IsZero() && s.to == 0 && end.Sub(s.at) < set.grace()+rolloutSlack {
		return partOfRollout, next
	}
	if newest := h.newest(); newest == set && p.known {
		if p.done.IsZero() || !s.at.After(p.done) {
			return partOfRollout, began
		}
		return ofDeployment, began
	}
	// The other one can be among the events that nobody has any more.
	if slices.ContainsFunc(holes, func(l lost) bool {
		return l.text == "" && l.before.After(s.at) && (end.IsZero() || l.after.Before(end))
	}) {
		return unclear, began
	}
	if end.IsZero() && slices.ContainsFunc(h.all, func(v version) bool { return v.name != set.name && v.replicas > 0 }) {
		return partOfRollout, began
	}
	if slices.ContainsFunc(append([]time.Time{set.created}, rolled...), func(t time.Time) bool {
		d := s.at.Sub(t)
		return d > -rolloutSlack && d < rolloutScaling
	}) {
		return nearRollout, began
	}
	return ofDeployment, began
}

// autoscalers lists what the autoscalers did, and notes what they scale.
func (r *run) autoscalers(ctx context.Context, ev *events) {
	hpas := newWorkloads()
	hpas.complete = r.eachOr(ctx, "horizontalpodautoscalers", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return r.client.AutoscalingV2().HorizontalPodAutoscalers(r.opt.Namespace).List(ctx, o)
	}, func(o runtime.Object) {
		h := o.(*autoscalingv2.HorizontalPodAutoscaler)
		k := key(h.Namespace, h.Name)
		hpas.seen[k] = true
		ev.auto[strings.ToLower(h.Spec.ScaleTargetRef.Kind)+"/"+key(h.Namespace, h.Spec.ScaleTargetRef.Name)] = true
		target := strings.ToLower(h.Spec.ScaleTargetRef.Kind) + "/" + h.Spec.ScaleTargetRef.Name
		known := false
		for _, e := range ev.rescaled[k] {
			r.add(Change{At: e.at, Kind: KindScale, Object: ref("hpa", h), Text: "scaled " + target + ": " + e.message, Source: FromEvent})
			known = known || h.Status.LastScaleTime != nil && e.at.Sub(h.Status.LastScaleTime.Time).Abs() < rolloutSlack
		}
		if t := h.Status.LastScaleTime; t != nil && !known {
			r.add(Change{At: t.Time, Kind: KindScale, Object: ref("hpa", h), Text: fmt.Sprintf("scaled %s, which has %d replicas now", target, h.Status.CurrentReplicas), Source: FromStatus})
		}
		r.miss(ref("hpa", h), "scale event(s)", ev.lost[ref("hpa", h)])
		r.object(KindScale, "hpa", h, fmt.Sprintf("scales %s up to %d replicas", target, h.Spec.MaxReplicas))
	})
	ev.there["horizontalpodautoscaler"] = hpas
}

// scaling adds the changes of the replicas of one Deployment, and returns the times
// of those it told. An autoscaler tells its own.
func (r *run) scaling(k string, h *history, m *metav1.ObjectMeta, p progress, rolled []time.Time, ev *events) []time.Time {
	r.miss("deployment/"+k, "scale event(s)", ev.lost["deployment/"+k])
	if ev.auto["deployment/"+k] {
		r.wentOn(k, h, p, nil, nil)
		return nil
	}
	var told []time.Time
	var going *scaling // the last event of a rollout that began before the window
	var of *version
	for i, s := range ev.scaled[k] {
		if !r.in(s.at) {
			continue
		}
		c := Change{At: s.at, Kind: KindScale, Object: "deployment/" + k, Source: FromEvent}
		what, began := h.means(s, ev.scaled[k], ev.lost["deployment/"+k], rolled, p)
		if what == nearRollout {
			if what = unclear; r.in(began.created) {
				what = partOfRollout // its own line is enough
			}
		}
		switch what {
		case partOfRollout:
			if began.created.Before(r.from) && !began.reused && (going == nil || s.at.After(going.at)) {
				going, of = &ev.scaled[k][i], began
			}
			continue
		case ofDeployment:
			c.Text = fmt.Sprintf("scaled to %d replicas", s.to)
			if s.from >= 0 {
				c.Text = fmt.Sprintf("scaled from %d to %d replicas", s.from, s.to)
			}
			if m != nil {
				c.By = editor(m, s.at, "f:spec", "f:replicas")
			}
		case unclear:
			c.Hint = true
			c.Text = fmt.Sprintf("the pods of one of its versions went to %d, and whether that is a rollout or the size of the Deployment is not known", s.to)
		}
		r.add(c)
		told = append(told, s.at)
	}
	r.wentOn(k, h, p, going, of)
	return told
}

// wentOn has a line for a rollout that began before the window and was not over. The
// events show it, and the Deployment itself, which also knows it when Kubernetes dropped
// the events.
func (r *run) wentOn(k string, h *history, p progress, going *scaling, of *version) {
	c := Change{Kind: KindRollout, Object: "deployment/" + k, Source: FromEvent}
	what := "still went on"
	if going != nil {
		c.At = going.at
	}
	if v := h.newest(); v != nil && !v.reused && p.known && v.created.Before(r.from) && p.at.After(v.created) && r.in(p.at) && (of == nil || of == v) {
		if of = v; !p.done.IsZero() {
			what = "ended"
		}
		if !p.done.IsZero() || p.at.After(c.At) {
			c.At, c.Source = p.at, FromStatus
		}
	}
	if of == nil {
		return
	}
	c.Text = fmt.Sprintf("the rollout of revision %d %s. It began at %s", of.revision, what, of.created.UTC().Format(stamp+" UTC"))
	r.add(c)
}

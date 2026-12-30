package changes

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/redact"
)

// version is a ReplicaSet or a ControllerRevision.
type version struct {
	name     string
	created  time.Time
	written  time.Time // the last write to the object, if it says one
	revision int64
	replicas int32
	template *corev1.PodTemplateSpec
	// reused is set when a rollback took the version again. That gave it a new
	// number. first is the one it was made with, or 0 when that is not certain.
	reused bool
	first  int64
}

// grace is how long its pods can take to end.
func (v *version) grace() time.Duration {
	if v.template == nil || v.template.Spec.TerminationGracePeriodSeconds == nil {
		return 30 * time.Second
	}
	return time.Duration(*v.template.Spec.TerminationGracePeriodSeconds) * time.Second
}

// history has the versions of one workload.
type history struct {
	all    []version // by creation, after sort
	sorted bool
}

// keepTemplates is how many of the versions before the window keep their template,
// the ones with the highest numbers. A cluster can have ten versions of each workload.
const keepTemplates = 3

func (h *history) put(r *run, v version) {
	h.all = append(h.all, v)
	var old []*version
	for i := range h.all {
		if v := &h.all[i]; v.created.Before(r.from) && v.template != nil {
			old = append(old, v)
		}
	}
	if len(old) <= keepTemplates {
		return
	}
	last := slices.MaxFunc(old, func(a, b *version) int { return a.created.Compare(b.created) })
	low := slices.MinFunc(old, func(a, b *version) int {
		if (a == last) != (b == last) {
			return map[bool]int{true: 1, false: -1}[a == last]
		}
		return cmp.Compare(a.revision, b.revision)
	})
	low.template = nil
}

// sort brings the versions in order and finds the ones that were used again: they
// are older than a version with a lower number.
func (h *history) sort() {
	if h.sorted {
		return
	}
	h.sorted = true
	slices.SortFunc(h.all, func(a, b version) int {
		return cmp.Or(a.created.Compare(b.created), cmp.Compare(a.revision, b.revision))
	})
	low := int64(-1)
	for i := len(h.all) - 1; i >= 0; i-- {
		v := &h.all[i]
		if low >= 0 && v.revision > low {
			v.reused = true
			continue
		}
		v.first, low = v.revision, v.revision
	}
	// Numbers go up by one. So the first number of a version is certain when
	// exactly the ones between its neighbours are missing.
	before := int64(0)
	for i := 0; i < len(h.all); i++ {
		if !h.all[i].reused {
			before = h.all[i].first
			continue
		}
		end := i
		for h.all[end].reused { // the newest one is never reused
			end++
		}
		if h.all[end].first-before-1 == int64(end-i) {
			for j := i; j < end; j++ {
				h.all[j].first = before + int64(j-i) + 1
			}
		}
		i = end - 1
	}
}

func (h *history) newest() *version {
	var out *version
	for i := range h.all {
		if out == nil || h.all[i].revision > out.revision {
			out = &h.all[i]
		}
	}
	return out
}

// ran is the version that had a number, or nil when nobody knows it any more.
func (h *history) ran(n int64) *version {
	if n <= 0 {
		return nil
	}
	for i := range h.all {
		if v := &h.all[i]; v.revision == n || v.first == n {
			return v
		}
	}
	return nil
}

// change says what differs from the version that had the number before.
func (h *history) change(v *version, n int64) string {
	p := h.ran(n - 1)
	if p == nil {
		return ", and the version before is gone, so what changed is not known"
	}
	if p.template == nil || v.template == nil {
		return ", and it could not be compared with the version before"
	}
	if s := diffText(p.template, v.template); s != "" {
		return ": " + s
	}
	return ", and the compared fields are the same as in the version before"
}

// versions adds the rollouts of a workload, and returns their times.
func (r *run) versions(object string, h *history, meta *metav1.ObjectMeta) []time.Time {
	h.sort()
	var out []time.Time
	for i := range h.all {
		v := &h.all[i]
		if !r.in(v.created) {
			continue
		}
		out = append(out, v.created)
		if h.ran(v.first-1) == nil && meta != nil && v.created.Sub(meta.CreationTimestamp.Time).Abs() < rolloutSlack {
			continue // the first version is the creation, which has its own line
		}
		c := Change{At: v.created, Kind: KindRollout, Object: object, Source: FromCreation, Text: fmt.Sprintf("new version, revision %d", v.revision)}
		if v.reused {
			c.Text = "new version, which was used again later" // the number is from then
		}
		c.Text += h.change(v, v.first)
		if meta != nil {
			c.By = editor(meta, v.created, "f:spec", "f:template")
		}
		r.add(c)
	}
	return out
}

// reuse is a rollback, and when it can have been.
type reuse struct {
	v             *version
	after, before time.Time // before is zero when nothing bounds it
}

func (h *history) rollbacks() []reuse {
	h.sort()
	var out []reuse
	for i := range h.all {
		v := &h.all[i]
		if !v.reused {
			continue
		}
		u := reuse{v: v}
		for j := range h.all {
			o := &h.all[j]
			switch {
			case o.revision < v.revision && o.created.After(u.after):
				u.after = o.created
			case o.revision > v.revision && !o.reused && (u.before.IsZero() || o.created.Before(u.before)):
				u.before = o.created
			}
		}
		out = append(out, u)
	}
	return out
}

func (u reuse) fits(t time.Time) bool {
	return t.After(u.after) && (u.before.IsZero() || !t.After(u.before))
}

func (h *history) wentBack(u reuse) string {
	now := "now"
	if !u.before.IsZero() {
		now = "then"
	}
	return fmt.Sprintf("went back to an older version, %s revision %d", now, u.v.revision) + h.change(u.v, u.v.revision)
}

// undated names a rollback that can be in the window, and whose time is not known.
func (r *run) undated(object string, h *history, u reuse) {
	if u.fits(u.v.written) { // the rollback wrote to it, so it was not later
		u.before = u.v.written
	}
	if u.after.After(r.to) || !u.before.IsZero() && u.before.Before(r.from) {
		return
	}
	after := u.after.UTC()
	out := Undated{Object: object, After: &after}
	if !u.before.IsZero() {
		before := u.before.UTC()
		out.Before = &before
	}
	if n := h.newest(); u.v != n {
		u.before = n.created // only for the word
	} else {
		u.before = time.Time{}
	}
	out.Text = short(redact.Scrub(h.wentBack(u)))
	r.res.Undated = append(r.res.Undated, out)
}

// wentBack finds the rollbacks of a Deployment, and returns their times. They take
// an old ReplicaSet again, which keeps its creation time, so only the scale event
// tells when.
func (r *run) wentBack(object string, h *history, scaled []scaling) []time.Time {
	var out []time.Time
	for _, u := range h.rollbacks() {
		i := slices.IndexFunc(scaled, func(s scaling) bool { return s.set == u.v.name && s.up && s.from <= 0 && u.fits(s.at) })
		if i < 0 {
			// The controller writes to the ReplicaSet at every scaling, so its last
			// write is only the latest time that is possible.
			r.undated(object, h, u)
			continue
		}
		r.add(Change{At: scaled[i].at, Kind: KindRollout, Object: object, Text: h.wentBack(u), Source: FromEvent})
		out = append(out, scaled[i].at)
	}
	return out
}

// revised is wentBack for ControllerRevisions. Their controller writes to one only
// to give it the new number, or to adopt it.
func (r *run) revised(object string, h *history, meta *metav1.ObjectMeta) []time.Time {
	var out []time.Time
	for _, u := range h.rollbacks() {
		at := u.v.written
		if !r.in(at) || !u.fits(at) {
			r.undated(object, h, u)
			continue
		}
		c := Change{At: at, Kind: KindRollout, Object: object, Source: FromManager, Hint: true,
			Text: h.wentBack(u) + ". The time is that of the last write to this version, so it was then or before"}
		if meta != nil {
			c.By = editor(meta, at, "f:spec", "f:template")
		}
		r.add(c)
		out = append(out, at)
	}
	return out
}

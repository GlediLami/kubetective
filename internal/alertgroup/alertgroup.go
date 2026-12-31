// Package alertgroup gives one answer for a notification with many alerts. It
// investigates the targets one after the other, and says which alerts have the
// same cause. An alert counts as explained only when the facts of its own target
// name that cause and the alert is known to be about such a thing.
package alertgroup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/together"
	"github.com/GlediLami/kubetective/pkg/api"
)

const (
	// MaxTargets is how many targets of one notification are investigated.
	MaxTargets = 10
	// maxPods is how many pods are read to find the ones of one workload.
	maxPods = 50
	// Budget is the time for all investigations of a notification.
	Budget = 2*time.Minute + 15*time.Second
	// oneTarget is the longest that a single one may take.
	oneTarget = time.Minute
	// tooLate is when no further one is started.
	tooLate = 10 * time.Second
)

// Options are what an answer needs from the outside.
type Options struct {
	Investigate func(ctx context.Context, target model.ResourceRef, a *model.FiringAlert) (*api.InvestigationResult, error)
	// Pod reads one pod. Without it every pod is a target of its own.
	Pod    func(ctx context.Context, ns, name string) (*corev1.Pod, error)
	Budget time.Duration // 0 means Budget
}

// Answer is what the investigations of one notification found.
type Answer struct {
	Group *model.AlertGroup
	// Results are the finished investigations, in the order of the payload.
	Results []*api.InvestigationResult
	// Left are targets that nobody looked at. The next notification has to.
	Left []model.ResourceRef
	// Missing counts the targets without a result.
	Missing int
}

// unit is one investigation, for a target and for pods of the same ReplicaSet.
type unit struct {
	target model.ResourceRef
	pod    *corev1.Pod
	more   map[model.ResourceRef]*corev1.Pod
	res    *api.InvestigationResult
	cause  *together.Cause
	failed string // why there is no result
}

// Run investigates the targets of a payload. It fails only when nothing at all
// could be investigated.
func Run(ctx context.Context, p *alert.Payload, opt Options) (*Answer, error) {
	if opt.Budget == 0 {
		opt.Budget = Budget
	}
	whole, cancel := context.WithTimeout(ctx, opt.Budget)
	defer cancel()
	whole = collect.ShareLists(whole)
	units := unitsOf(whole, p, opt)
	a := &Answer{}
	var lastErr error
	for i, u := range units {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if end, _ := whole.Deadline(); i >= MaxTargets {
			u.failed = fmt.Sprintf("not looked at, because one answer covers %d targets", MaxTargets)
		} else if time.Until(end) < min(tooLate, opt.Budget/10) {
			u.failed = "not looked at, because the time ran out"
		}
		if u.failed != "" {
			a.Left = append(a.Left, u.all()...)
			continue
		}
		one, stop := context.WithTimeout(whole, oneTarget)
		res, err := opt.Investigate(one, u.target, firingFor(p, u.target))
		stop()
		if err == nil && res.Incident == nil {
			err = errors.New("the investigation has no result")
		}
		if err != nil {
			lastErr = err
			u.failed = "could not be investigated, see the server log"
			slog.Warn("target of an alert group not investigated", "target", u.target.String(), "error", err)
			continue
		}
		u.res, u.cause = res, together.Of(res)
		a.Results = append(a.Results, res)
	}
	if len(a.Results) == 0 {
		if lastErr == nil {
			lastErr = context.DeadlineExceeded
		}
		return nil, lastErr
	}
	a.Group, a.Missing = group(p, units), len(units)-len(a.Results)
	return a, nil
}

func (u *unit) all() []model.ResourceRef {
	out := []model.ResourceRef{u.target}
	for r := range u.more {
		out = append(out, r)
	}
	return out
}

func firingFor(p *alert.Payload, target model.ResourceRef) *model.FiringAlert {
	for _, a := range p.Alerts {
		if a.Target == target {
			return &model.FiringAlert{Name: a.Display(), Provider: string(p.Kind)}
		}
	}
	return p.Firing()
}

// unitsOf puts pods with the same controller together: the ten pods of one
// ReplicaSet need one investigation.
func unitsOf(ctx context.Context, p *alert.Payload, opt Options) []*unit {
	var out []*unit
	byOwner := map[string]*unit{}
	reads := 0
	targets := p.Targets()
	for _, t := range targets {
		u := &unit{target: t, more: map[model.ResourceRef]*corev1.Pod{}}
		if t.Kind == "pod" && t.Namespace != "" && opt.Pod != nil && len(targets) > 1 && reads < maxPods {
			reads++
			// A pod that cannot be read stays a target of its own.
			if pod, err := opt.Pod(ctx, t.Namespace, t.Name); err == nil && pod != nil {
				u.pod = pod
				if owner := metav1.GetControllerOf(pod); owner != nil {
					key := string(owner.UID) + "/" + t.Namespace + "/" + owner.Kind + "/" + owner.Name + "/" + pod.Labels["controller-revision-hash"]
					if first := byOwner[key]; first != nil {
						first.more[t] = pod
						continue
					}
					byOwner[key] = u
				}
			}
		}
		out = append(out, u)
	}
	return out
}

// group sorts every alert of the payload to a cause, or says why not.
func group(p *alert.Payload, units []*unit) *model.AlertGroup {
	g := &model.AlertGroup{Alerts: len(p.Alerts), Targets: len(p.Targets()), Causes: []model.SharedCause{}, NotExplained: []model.GroupedAlert{},
		AnsweredBefore: p.Before, Truncated: p.Truncated}
	of := map[model.ResourceRef]*unit{}
	members, behind := map[string][]*unit{}, map[string]*unit{}
	for _, u := range units {
		for _, t := range u.all() {
			of[t] = u
		}
		if u.cause != nil {
			members[u.cause.Key()] = append(members[u.cause.Key()], u)
		}
	}
	for key, list := range members {
		all := make([]*together.Cause, len(list))
		for i, u := range list {
			all[i] = u.cause
		}
		c := together.Join(all)
		if c.Kind == together.Service {
			behind[key] = serving(units, c.Name)
		}
		if i := slices.IndexFunc(units, func(u *unit) bool {
			return c.Kind == together.Provisioner && u.res != nil && u.target.String() == c.Name
		}); i >= 0 {
			behind[key] = units[i]
		}
		if len(list) < 2 && behind[key] == nil {
			continue
		}
		s := model.SharedCause{ID: key, Kind: c.Kind, Name: c.Name, Text: c.Text, Next: c.Next, Confidence: 1,
			Explains: []model.GroupedAlert{}, Possible: []model.GroupedAlert{}, Record: report.RecordName(list[0].res)}
		var who []*model.Who
		for _, u := range list {
			s.Confidence = min(s.Confidence, score.Top(u.res.Hypotheses).Score.Score)
			who = append(who, u.res.Who)
		}
		s.Who = together.Who(who)
		if b := behind[key]; b != nil {
			s.Behind, s.BehindCause, s.Record = b.target.String(), claim(b.res), report.RecordName(b.res)
		}
		g.Causes = append(g.Causes, s)
	}
	sort.Slice(g.Causes, func(i, j int) bool {
		a, b := g.Causes[i], g.Causes[j]
		if len(members[a.ID]) != len(members[b.ID]) {
			return len(members[a.ID]) > len(members[b.ID])
		}
		return a.ID < b.ID
	})
	for _, a := range p.Alerts {
		one := model.GroupedAlert{Alert: a.Display(), About: a.About()}
		if a.Target.Name == "" {
			one.Reason = cmp.Or(a.Why, "it names no Kubernetes target")
			g.NotExplained = append(g.NotExplained, one)
			continue
		}
		one.Target = a.Target.String()
		u := of[a.Target]
		if u.res == nil {
			one.Reason = u.failed
			g.NotInvestigated++
			g.NotExplained = append(g.NotExplained, one)
			continue
		}
		one.Record = report.RecordName(u.res)
		i := slices.IndexFunc(g.Causes, func(s model.SharedCause) bool {
			return u.cause != nil && s.ID == u.cause.Key() || behind[s.ID] == u
		})
		if i < 0 {
			one.Reason = own(u, a.Target)
			g.NotExplained = append(g.NotExplained, one)
			continue
		}
		into(&g.Causes[i], one, a, u, behind[g.Causes[i].ID] == u && (u.cause == nil || u.cause.Key() != g.Causes[i].ID))
	}
	return g
}

// serving is the unit that others reach through a service, if it has an alert
// and is broken itself.
func serving(units []*unit, service string) *unit {
	for _, u := range units {
		if u.res == nil || score.Top(u.res.Hypotheses) == nil {
			continue
		}
		for _, d := range u.res.Dependents {
			if u.res.Incident.Target.Namespace+"/"+d.Service == service {
				return u
			}
		}
	}
	return nil
}

// into adds an alert to a cause, as explained or as possible.
func into(s *model.SharedCause, one model.GroupedAlert, a alert.Single, u *unit, root bool) {
	ok, why := report.Explains(a.Name, u.res)
	if pod, folded := u.more[a.Target]; ok && folded {
		ok, why = samePod(s, pod, u)
	}
	if root && ok {
		one.Reason = "this is what the others need"
	}
	if ok {
		s.Explains = append(s.Explains, one)
		return
	}
	one.Reason = why
	s.Possible = append(s.Possible, one)
}

// samePod reports whether what holds for one pod of a ReplicaSet holds for this
// one, which was not investigated.
func samePod(s *model.SharedCause, pod *corev1.Pod, u *unit) (bool, string) {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return false, "this pod is ready now"
		}
	}
	if s.Kind == together.Node && pod.Spec.NodeName != s.Name {
		return false, "this pod runs on another node than " + u.target.Name
	}
	return true, ""
}

// own says what was found on a target that shares its cause with no other.
func own(u *unit, target model.ResourceRef) string {
	where := ""
	if _, folded := u.more[target]; folded {
		where = "the same ReplicaSet or StatefulSet as " + u.target.String() + ", where "
	}
	inc := u.res.Incident
	switch {
	case report.NotFound(u.res) != "":
		return "the target does not exist"
	case inc.Status == model.StatusNoData:
		return "the target could not be read"
	case score.Top(u.res.Hypotheses) == nil && analyze.TooEarly(u.res.Observations) != "":
		return where + "too early to say: " + analyze.TooEarly(u.res.Observations) + unread(u.res)
	case inc.Status == analyze.StatusStarting:
		return where + "too early to say" + unread(u.res)
	case score.Top(u.res.Hypotheses) == nil && len(inc.Unexplained) > 0:
		return where + "it is broken, and the cause is unknown" + unread(u.res)
	case score.Top(u.res.Hypotheses) == nil:
		return where + "no Kubernetes fault was found" + unread(u.res)
	}
	return where + "another cause was found: " + claim(u.res)
}

// unread says what could not be read. Without it, "no fault was found" sounds as if
// all was well.
func unread(res *api.InvestigationResult) string {
	out := ""
	if res.Incident.Note != "" {
		out = ". " + strings.TrimSuffix(res.Incident.Note, ".")
	}
	if s := report.Gaps(res); s != "" {
		out += ". Not checked: " + s
	}
	return out
}

func claim(res *api.InvestigationResult) string {
	top := score.Top(res.Hypotheses)
	if top == nil {
		return ""
	}
	return fmt.Sprintf("%s (%.0f%%)", top.Claim, top.Score.Score*100)
}

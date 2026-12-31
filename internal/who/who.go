// Package who says who has to act on a verdict: the owner of the workload,
// whoever set a rule in the cluster, or whoever runs the cluster.
//
// People forward this answer to another team, so a wrong one is worse than none.
// Everything that the facts do not settle is unclear.
package who

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

// near is how many points two causes may be apart and still count as close. It is
// one strong piece of evidence.
const near = score.WeightStrong

// maxHidden bounds the list of what was not visible.
const maxHidden = 6

// answer is a side with the fact behind it.
type answer struct {
	side     model.Side
	reason   string
	resource string // when the owner of something else has to act
}

func workload(format string, args ...any) answer {
	return answer{side: model.SideWorkload, reason: fmt.Sprintf(format, args...)}
}
func setup(format string, args ...any) answer {
	return answer{side: model.SideSetup, reason: fmt.Sprintf(format, args...)}
}
func platform(format string, args ...any) answer {
	return answer{side: model.SidePlatform, reason: fmt.Sprintf(format, args...)}
}
func unclear(format string, args ...any) answer {
	return answer{side: model.SideUnclear, reason: fmt.Sprintf(format, args...)}
}

// view is one hypothesis with the facts it cites.
type view struct {
	h      *model.Hypothesis
	res    *api.InvestigationResult
	labels map[string]string // key of the evidence to its text
	facts  []model.Observation
	at     model.ResourceRef // what the hypothesis is about
}

func look(res *api.InvestigationResult, h *model.Hypothesis) *view {
	v := &view{h: h, res: res, labels: map[string]string{}, at: Subject(res, h)}
	byID := map[string]model.Observation{}
	for _, o := range res.Observations {
		byID[o.ID] = o
	}
	evidence := map[string]model.Evidence{}
	for _, e := range res.Evidence {
		evidence[e.ID] = e
	}
	if h.Score == nil {
		return v
	}
	for _, l := range h.Score.Lines {
		v.labels[l.EvidenceID[strings.LastIndex(l.EvidenceID, ".")+1:]] = l.Label
		if l.Delta <= 0 {
			continue
		}
		for _, id := range evidence[l.EvidenceID].Facts {
			if o, ok := byID[id]; ok {
				v.facts = append(v.facts, o)
			}
		}
	}
	return v
}

// Subject is the resource that a hypothesis is about. Its id holds only the
// name, so a cited fact with that name decides, and then any fact with it.
func Subject(res *api.InvestigationResult, h *model.Hypothesis) model.ResourceRef {
	name := h.ID[strings.Index(h.ID, ".")+1:]
	cited := map[string]bool{}
	for _, e := range res.Evidence {
		if slices.Contains(h.Evidence, e.ID) {
			for _, f := range e.Facts {
				cited[f] = true
			}
		}
	}
	var named, first model.ResourceRef
	for _, o := range res.Observations {
		switch {
		case cited[o.ID] && o.Resource.Name == name:
			return o.Resource
		case o.Resource.Name == name && named.Name == "":
			named = o.Resource
		case cited[o.ID] && first.Name == "":
			first = o.Resource
		}
	}
	for _, r := range []model.ResourceRef{named, first} {
		if r.Name != "" {
			return r
		}
	}
	return res.Incident.Target
}

func (v *view) has(key string) bool { _, ok := v.labels[key]; return ok }

// messages is the free text of the cited facts.
func (v *view) messages() string {
	var out []string
	for _, o := range v.facts {
		if m, _ := o.Payload["message"].(string); m != "" {
			out = append(out, m)
		}
	}
	return strings.Join(out, "\n")
}

// about returns the facts of one kind on the resource of the hypothesis.
func (v *view) about(kind string) []model.Observation {
	var out []model.Observation
	for _, o := range v.res.Observations {
		if o.Kind == kind && o.Resource == v.at {
			out = append(out, o)
		}
	}
	return out
}

// unread returns the first of these kinds that could not be read, or "".
func (v *view) unread(kinds ...string) string {
	for _, o := range v.res.Observations {
		if r, _ := o.Payload["resource"].(string); o.Kind == "read.failed" && slices.Contains(kinds, r) {
			return r
		}
	}
	return ""
}

// Decide answers who has to act, or returns nil when nothing is wrong. Call it
// last: it reads the evidence gaps too.
func Decide(res *api.InvestigationResult) *model.Who {
	if res == nil || res.Incident == nil {
		return nil
	}
	top := score.Top(res.Hypotheses)
	var a answer
	at := res.Incident.Target
	switch {
	case top != nil:
		v := look(res, top)
		at = v.at
		a = settle(v)
		if a.side == model.SideWorkload && a.resource == "" && nodeHealthy(v) {
			a.reason += " The node looks healthy."
		}
	case res.Incident.Status == model.StatusUnknown:
		a = unclear("Something is broken, and no rule explains it.")
	case res.Incident.Status == model.StatusNoData:
		a = unclear("The target was not found or could not be read.")
	default:
		return nil
	}
	w := &model.Who{Side: a.side, Reason: a.reason, Resource: a.resource, NotVisible: hidden(res)}
	upstream := a.resource
	if a.side == model.SideUnclear && top != nil {
		// The owner of the target has nothing to do with a service that is down.
		if up, ok := Upstream(res, top); ok {
			upstream = up.String()
		}
	}
	w.Owner = owner(res, at, upstream)
	return w
}

// settle decides for the top hypothesis, and gives up when a close second one
// belongs to somebody else.
func settle(v *view) answer {
	a := decide(v)
	if a.side == model.SideUnclear {
		return a
	}
	for i := range v.res.Hypotheses {
		h := &v.res.Hypotheses[i]
		if h == v.h || h.ID == v.h.ID || h.Score == nil || h.Status == model.StatusRuledOut || h.Score.Margin <= 0 ||
			v.h.Score.Margin-h.Score.Margin > near || contradicted(h) {
			continue
		}
		// A crash or a failing probe is what the other causes look like from
		// outside. It does not compete with a cause that explains it.
		if rules[h.Category].symptom && !rules[v.h.Category].symptom {
			continue
		}
		b := decide(look(v.res, h))
		if b.side != a.side || b.resource != a.resource {
			one, other := apart(v.h.Claim, h.Claim)
			if one == other {
				return unclear("Two causes are close and can belong to different owners.")
			}
			return unclear("Two causes are close and can belong to different owners: %s, and %s.", one, other)
		}
	}
	return a
}

// contradicted reports a hypothesis that another fact already argues against.
func contradicted(h *model.Hypothesis) bool {
	return slices.ContainsFunc(h.Score.Lines, func(l model.ScoreLine) bool { return l.Delta < 0 })
}

func decide(v *view) answer {
	r, ok := rules[v.h.Category]
	if !ok {
		return unclear("No rule says who owns this kind of cause.")
	}
	a := answer{side: r.side, reason: r.why}
	if r.decide != nil {
		if a = r.decide(v); a.reason == "" {
			a.reason = r.why
		}
	}
	if a.side == model.SideUnclear {
		return a
	}
	if a.side == model.SideWorkload && a.resource == "" {
		if b, ok := v.added(); ok {
			return b
		}
	}
	if kind := v.unread(r.needs...); kind != "" {
		return unclear("KubeTective could not read %s, and that can change the answer.", kind)
	}
	return a
}

// nodeHealthy reports that the nodes were read, also the one of the pod, and that none has
// a problem.
func nodeHealthy(v *view) bool {
	ready, node, read := false, "", false
	for _, o := range v.about("pod.state") {
		node, _ = o.Payload["node"].(string)
	}
	for _, o := range v.res.Observations {
		if o.Kind != "node.condition" {
			continue
		}
		read = read || o.Resource.Name == node
		typ, _ := o.Payload["type"].(string)
		status, _ := o.Payload["status"].(string)
		switch {
		case typ == "Ready" && status == "True":
			ready = true
		case typ == "Ready" || status == "True":
			return false
		}
	}
	return ready && (read || node == "") && v.at.Kind == "pod"
}

// badNode says what is wrong with the node of the pod, or "".
func (v *view) badNode() string {
	at := ""
	for _, o := range v.about("pod.state") {
		at, _ = o.Payload["node"].(string)
	}
	for _, o := range v.res.Observations {
		if o.Kind != "node.condition" || at != "" && o.Resource.Name != at {
			continue
		}
		typ, _ := o.Payload["type"].(string)
		status, _ := o.Payload["status"].(string)
		switch {
		case typ == "Ready" && status != "True":
			return "its node " + o.Resource.Name + " is not ready"
		case typ != "Ready" && status == "True":
			return "its node " + o.Resource.Name + " reports " + typ
		}
	}
	return ""
}

// ControlPlane is what no collector reads: the API server, the scheduler and the
// controllers of Kubernetes.
const ControlPlane = "control plane"

// ControlPlaneMatters reports that a problem there could be behind the top cause.
func ControlPlaneMatters(res *api.InvestigationResult) bool {
	top := score.Top(res.Hypotheses)
	if top == nil || res.Who == nil {
		return false
	}
	switch res.Who.Side {
	case model.SidePlatform:
		// dependency-watchdog acts when nodes do not reach the API server.
		return rules[top.Category].control || top.Category == model.CatScaledDown
	case model.SideUnclear:
		return rules[top.Category].control
	}
	return false
}

// hidden lists what the answer could not take into account.
func hidden(res *api.InvestigationResult) []string {
	var out []string
	add := func(s string) {
		if s != "" && !slices.Contains(out, s) && len(out) < maxHidden {
			out = append(out, s)
		}
	}
	if !slices.ContainsFunc(res.Observations, func(o model.Observation) bool {
		return o.Kind == "node.condition" || o.Kind == "scheduling.nodes"
	}) {
		add("nodes")
	}
	for _, g := range res.EvidenceGaps {
		if g.Category == model.GapPermission || g.Category == model.GapReadFailed {
			add(g.Expected)
		}
	}
	// No collector looks at it, also with every right.
	if len(out) == maxHidden {
		out = out[:maxHidden-1]
	}
	add(ControlPlane)
	return out
}

var sentenceRE = regexp.MustCompile(`^(.*?)(?:[.:;(] ?|$)`)

// apart shortens two claims, and keeps what tells them apart: two drains of one node
// differ in the budget, which stands behind the first part.
func apart(a, b string) (one, other string) {
	if one, other = short(a), short(b); one != other {
		return one, other
	}
	_, x, _ := strings.Cut(a, ": ")
	_, y, _ := strings.Cut(b, ": ")
	if x, y = part(x, 160), part(y, 160); x != "" && y != "" && x != y {
		return x, y
	}
	return analyze.Short(a, 200), analyze.Short(b, 200)
}

// short is the first part of a claim, for a sentence that names two of them.
func short(claim string) string { return part(claim, 60) }

func part(claim string, most int) string {
	s := strings.TrimSpace(sentenceRE.FindStringSubmatch(claim)[1])
	if s == "" {
		s = claim
	}
	return analyze.Short(s, most)
}

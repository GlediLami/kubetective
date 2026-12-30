package cli

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

// justNamed is how long a workload that was named needs no pointer for another
// alert about the same fault.
const justNamed = 10 * time.Minute

// heard is what a channel was told about one workload and one cause.
type heard struct {
	at         time.Time
	severities []string // labels of its alerts
	verdict    model.Severity
	claim      string
	alerts     map[string]time.Time // when each alert began to fire
}

// affected is one alert of a notification, with what was found on its target.
type affected struct {
	alert.Single
	from     alert.Kind
	res      *api.InvestigationResult // nil for a pod that shares the result of another one
	explains bool
	why      string
}

func (f affected) target() string {
	if f.Target.Name == "" {
		return ""
	}
	return f.Target.String()
}

// name keeps the senders apart, because they do not agree on when it began.
func (f affected) name() string { return string(f.from) + " " + f.Name }

func (f affected) line() model.GroupedAlert {
	return model.GroupedAlert{Alert: f.Display(), Target: f.target(), Reason: f.why}
}

func (f affected) found() (model.Severity, string) {
	if f.res == nil {
		return "", ""
	}
	claim := ""
	if top := score.Top(f.res.Hypotheses); top != nil {
		claim = top.Claim
	}
	return f.res.Incident.Severity, claim
}

// hear notes the facts of a message that arrived.
func (e *explained) hear(now time.Time, facts []affected) {
	for _, f := range facts {
		h := e.heard[f.target()]
		if h == nil {
			h = &heard{alerts: map[string]time.Time{}}
			e.heard[f.target()] = h
		}
		h.at = now
		if f.Severity != "" && !slices.Contains(h.severities, f.Severity) {
			h.severities = append(h.severities, f.Severity)
		}
		sev, claim := f.found()
		if severityRank(sev) > severityRank(h.verdict) {
			h.verdict = sev
		}
		h.claim = cmp.Or(claim, h.claim)
		if t, ok := h.alerts[f.name()]; !ok || f.Since.After(t) {
			h.alerts[f.name()] = f.Since
		}
	}
}

// news is what the channel was not told yet: alerts on workloads that it does
// not know, and what is different about the others.
func (e *explained) news(facts []affected) (unnamed []model.GroupedAlert, changed []string) {
	add := func(s string) {
		if !slices.Contains(changed, s) {
			changed = append(changed, s)
		}
	}
	for _, f := range facts {
		h := e.heard[f.target()]
		if h == nil {
			unnamed = append(unnamed, f.line())
			continue
		}
		if alert.Higher(f.Severity, h.severities...) {
			s := fmt.Sprintf("%s: the severity of an alert is %s now", f.target(), report.Label(f.Severity))
			if len(h.severities) > 0 {
				s += ", it was " + report.Label(strings.Join(h.severities, " and "))
			}
			add(report.Line(s))
		}
		sev, claim := f.found()
		if severityRank(sev) > severityRank(h.verdict) && h.verdict != "" {
			add(report.Line(fmt.Sprintf("%s: the fault is %s now, it was %s", f.target(), sev, h.verdict)))
		}
		if claim != "" && h.claim != "" && claim != h.claim {
			add(report.Line(fmt.Sprintf("%s: the cause reads different now: %s", f.target(), claim)))
		}
		began, named := h.alerts[f.name()]
		switch {
		case named && !began.IsZero() && f.Since.After(began):
			again := f.line()
			again.Reason = "it was resolved and fires again since " + f.Since.UTC().Format("15:04 UTC")
			add(report.AlertLine(again))
		case !named && !f.explains:
			add(report.AlertLine(f.line()))
		}
	}
	return unnamed, changed
}

// recent reports that all of them were named a moment ago.
func (e *explained) recent(now time.Time, facts []affected) bool {
	return !slices.ContainsFunc(facts, func(f affected) bool {
		h := e.heard[f.target()]
		return h == nil || now.Sub(h.at) > justNamed
	})
}

// factsOf are the alerts of a notification about one target.
func factsOf(p *alert.Payload, res *api.InvestigationResult) []affected {
	alerts := p.Alerts
	if len(alerts) == 0 {
		alerts = []alert.Single{{Name: p.AlertName, Target: p.Target}}
	}
	var out []affected
	for _, a := range alerts {
		f := affected{Single: a, from: p.Kind, res: res}
		if f.explains, f.why = report.Explains(a.Name, res); a.Target.Name == "" {
			f.res, f.explains, f.why = nil, false, cmp.Or(a.Why, "it names no Kubernetes target")
		}
		out = append(out, f)
	}
	return out
}

// groupFacts are the alerts that a group puts to one cause and that its text names.
func groupFacts(p *alert.Payload, c model.SharedCause, results []*api.InvestigationResult) []affected {
	var out []affected
	for i, list := range [][]model.GroupedAlert{c.Explains, c.Possible} {
		for _, g := range report.Named(list) {
			f := affected{Single: alert.Single{Name: g.Alert}, from: p.Kind, explains: i == 0, why: g.Reason}
			for _, a := range p.Alerts {
				if a.Display() == g.Alert && a.Target.String() == g.Target {
					f.Single = a
				}
			}
			for _, r := range results {
				if r.Incident.Target == f.Target {
					f.res = r
				}
			}
			out = append(out, f)
		}
	}
	return out
}

func behind(c model.SharedCause) string {
	if c.Behind == "" {
		return ""
	}
	return "Behind it is " + c.Behind + ": " + c.BehindCause
}

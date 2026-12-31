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
	cause      cause
	// alerts has when each series of each alert began to fire.
	alerts map[string]map[string]time.Time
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
	return model.GroupedAlert{Alert: f.Display(), About: f.About(), Target: f.target(), Reason: f.why}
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
			h = &heard{alerts: map[string]map[string]time.Time{}}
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
		if claim != "" {
			h.cause = causeOf(f.res)
		}
		series := h.alerts[f.name()]
		if series == nil {
			series = map[string]time.Time{}
			h.alerts[f.name()] = series
		}
		for _, x := range f.All() {
			if t, ok := series[x.ID]; !ok || x.Since.After(t) {
				series[x.ID] = x.Since
			}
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
		if claim != "" && h.cause != (cause{}) && !h.cause.same(causeOf(f.res)) {
			add(report.Line(fmt.Sprintf("%s: the cause reads different now: %s", f.target(), claim)))
		}
		if known := h.alerts[f.name()]; known != nil {
			for _, x := range f.All() {
				if why := again(known, x); why != "" {
					add(report.AlertLine(model.GroupedAlert{Alert: f.Display(), About: x.About, Target: f.target(), Reason: why}))
				}
			}
		} else if !f.explains {
			add(report.AlertLine(f.line()))
		}
	}
	return unnamed, changed
}

// again says what is new about a series of an alert whose name was told, or "".
func again(known map[string]time.Time, x alert.Series) string {
	since := ""
	if !x.Since.IsZero() {
		since = " since " + x.Since.UTC().Format("15:04 UTC")
	}
	began, told := known[x.ID]
	switch {
	case !told:
		return "one more alert of this name fires" + since
	case began.IsZero() || !x.Since.After(began):
		return ""
	case x.ID == "": // it can be the same one or another
		return "an alert of this name fires" + since
	}
	return "it was resolved and fires again" + since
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
			// Two machines that turned out to be one node are two alerts with one name.
			for _, a := range p.Alerts {
				if a.Display() != g.Alert || a.About() != g.About || a.Target.String() != g.Target {
					continue
				}
				f := affected{Single: a, from: p.Kind, explains: i == 0, why: g.Reason}
				for _, r := range results {
					if r.Incident.Target == f.Target {
						f.res = r
					}
				}
				out = append(out, f)
			}
		}
	}
	return out
}

// root is what was found behind a cause.
type root struct {
	text  string
	cause cause
}

func behind(c model.SharedCause, results []*api.InvestigationResult) root {
	if c.Behind == "" {
		return root{}
	}
	r := root{text: "Behind it is " + c.Behind + ": " + c.BehindCause, cause: cause{what: steady(c.BehindCause)}}
	for _, res := range results {
		if res.Incident.Target.String() == c.Behind {
			r.cause = causeOf(res)
		}
	}
	return r
}

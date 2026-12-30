package report

import (
	"fmt"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

// maxGroupLines keeps a list in a chat short. The JSON has every alert.
const maxGroupLines = 8

// Answered is an earlier answer with the same cause.
type Answered struct {
	At     time.Time
	Record string
	Link   string
	// Until is set when this is the last pointer to it: later alerts with this
	// cause get no answer before that time.
	Until time.Time
}

func (a Answered) line() string {
	s := "Answered at " + a.At.UTC().Format("15:04 UTC")
	if a.Record != "" {
		s += ", record " + a.Record
	}
	s += "."
	if !a.Until.IsZero() {
		s += " Further alerts with this cause get no answer here until " + a.Until.UTC().Format("15:04 UTC") + "."
	}
	return s
}

// Group answers a notification with alerts about several targets. A cause in
// known was explained a moment ago, so it is only named.
func Group(g *model.AlertGroup, meta model.ResultMeta, known map[string]Answered) string {
	var b strings.Builder
	line := func(format string, args ...any) { b.WriteString(clean(fmt.Sprintf(format, args...)) + "\n") }
	list := func(head string, alerts []model.GroupedAlert) {
		if len(alerts) == 0 {
			return
		}
		b.WriteString(head + " (" + fmt.Sprint(len(alerts)) + "):\n")
		for i, a := range alerts {
			if i == maxGroupLines {
				line("  - %d more", len(alerts)-i)
				break
			}
			b.WriteString("  - " + alertLine(a) + "\n")
		}
	}
	line("%s", groupHead(g))
	for _, c := range g.Causes {
		b.WriteString("\n")
		line("Common cause (%.0f%%): %s", c.Confidence*100, c.Text)
		if old, ok := known[c.ID]; ok {
			b.WriteString(old.line() + "\n")
		} else {
			if c.Behind != "" {
				line("Behind it is %s: %s", c.Behind, c.BehindCause)
			}
			line("Who acts: %s. %s", c.Who.Label(), c.Who.Reason)
			line("Next: %s", c.Next)
		}
		list("Explained", c.Explains)
		list("Maybe explained", c.Possible)
	}
	if len(g.NotExplained) > 0 {
		b.WriteString("\n")
		head := "Not explained"
		if len(g.Causes) == 0 {
			head = "Alerts"
		}
		list(head, g.NotExplained)
	}
	b.WriteString("\n")
	if g.AnsweredBefore > 0 {
		line("%d more alert(s) of this notification were about targets that were investigated a moment ago.", g.AnsweredBefore)
	}
	if g.Truncated > 0 {
		line("The sender left %d more alert(s) out, so nothing is known about them.", g.Truncated)
	}
	if name := clusterName(meta); name != "" {
		line("Cluster: %s", name)
	}
	for _, c := range g.Causes {
		if _, old := known[c.ID]; !old && c.Record != "" {
			line("Record: %s", c.Record)
		}
	}
	return Visible(strings.TrimRight(b.String(), "\n"))
}

func groupHead(g *model.AlertGroup) string {
	s := fmt.Sprintf("%d alerts are firing for %d targets.", g.Alerts, g.Targets)
	if len(g.Causes) == 0 {
		return s + " No common cause was found."
	}
	n, maybe := 0, 0
	for _, c := range g.Causes {
		n, maybe = n+len(c.Explains), maybe+len(c.Possible)
	}
	s += fmt.Sprintf(" The causes below explain %d of them", n)
	if maybe > 0 {
		s += fmt.Sprintf(", and maybe %d more", maybe)
	}
	return s + "."
}

// alertLine is one alert of a group. Its name was made safe by the alert
// package, and the scrubber would take a long one for a key.
func alertLine(a model.GroupedAlert) string {
	s := a.Alert
	if s == "" {
		s = "an alert without a name"
	}
	if a.Target != "" {
		s += " on " + clean(a.Target)
	}
	if a.Reason != "" {
		s += ": " + clean(a.Reason)
	}
	return s
}

// Pointer answers a single alert whose cause was explained a moment ago.
func Pointer(res *api.InvestigationResult, old Answered) string {
	top := score.Top(res.Hypotheses)
	label := "Same cause as before"
	if found := foundWhere(res, top); found != "" {
		label += ", " + found
	}
	first := clean(fmt.Sprintf("%s: %s", res.Incident.Target, res.Incident.Status)) + "\n" +
		clean(fmt.Sprintf("%s (%s): %s", label, confidence(res.Incident), top.Claim)) + "\n" + old.line()
	if res.Alert != nil {
		first = Firing(res.Alert) + "\n" + first
	}
	return Visible(first)
}

// GroupMarkdown is Group for a markdown report.
func GroupMarkdown(g *model.AlertGroup) string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	list := func(head string, alerts []model.GroupedAlert) {
		if len(alerts) > 0 {
			p("\n**%s**\n\n", head)
			for _, a := range alerts {
				p("- %s\n", mdEscaper.Replace(alertLine(a)))
			}
		}
	}
	p("## ALERTS\n\n%s\n", esc(groupHead(g)))
	for _, c := range g.Causes {
		p("\n### Common cause (%.0f%%): %s\n\n", c.Confidence*100, esc(c.Text))
		if c.Behind != "" {
			p("Behind it is %s: %s\n\n", code(c.Behind), esc(c.BehindCause))
		}
		p("**Who acts:** %s. %s\n\n**Next:** %s\n", esc(c.Who.Label()), esc(c.Who.Reason), esc(c.Next))
		list("Explained", c.Explains)
		list("Maybe explained", c.Possible)
	}
	list("Not explained", g.NotExplained)
	if g.Truncated > 0 {
		p("\nThe sender left %d more alert(s) out, so nothing is known about them.\n", g.Truncated)
	}
	return Visible(b.String() + "\n")
}

package report

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

// maxGroupLines keeps a list in a chat short. The JSON has every alert.
const maxGroupLines = 8

// maxGroupNames is how many more are named without their reason.
const maxGroupNames = 50

// Answered is an earlier answer with the same cause.
type Answered struct {
	At     time.Time
	Record string
	Link   string
	// Until is set when later alerts with this cause are answered before that time
	// only if they say something new.
	Until time.Time
	// News is what was not said in the earlier answers, made safe with Line or
	// AlertLine.
	News []string
}

func (a Answered) line() string {
	s := "Answered at " + a.At.UTC().Format("15:04 UTC")
	if a.Record != "" {
		s += ", record " + a.Record
	}
	s += "."
	if !a.Until.IsZero() {
		s += " Until " + a.Until.UTC().Format("15:04 UTC") + ", further alerts with this cause are answered here only when they say something new."
	}
	for _, n := range a.News {
		s += "\nNew: " + n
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
		b.WriteString(head + " (" + fmt.Sprint(len(alerts)) + "):\n" + alertLines(alerts))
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
	if more := Omitted(g.AnsweredBefore, g.Truncated); more != "" {
		b.WriteString(more + "\n")
	}
	if name := ClusterName(meta); name != "" {
		line("Cluster: %s", name)
	}
	for _, c := range g.Causes {
		if _, old := known[c.ID]; !old && c.Record != "" {
			line("Record: %s", c.Record)
		}
	}
	return Visible(strings.TrimRight(b.String(), "\n"))
}

// Omitted says which alerts of a notification the answer does not look at.
func Omitted(before, truncated int) string {
	var out []string
	if before > 0 {
		out = append(out, fmt.Sprintf("%d more alert(s) of this notification were investigated a moment ago.", before))
	}
	if truncated > 0 {
		out = append(out, fmt.Sprintf("The sender left %d more alert(s) out, so nothing is known about them.", truncated))
	}
	return strings.Join(out, "\n")
}

func groupHead(g *model.AlertGroup) string {
	s := fmt.Sprintf("%d alerts are firing for %d targets.", g.Alerts, g.Targets)
	if n := g.NotInvestigated; n > 0 { // a long list below leaves the reasons out
		s += fmt.Sprintf(" %d of them were not looked at.", n)
	}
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

// alertLines has a line for the first alerts of a list. Of the others it has the
// targets, so that nobody has to guess who is affected.
func alertLines(alerts []model.GroupedAlert) string {
	var b strings.Builder
	head := alerts[:min(len(alerts), maxGroupLines)]
	for _, a := range head {
		b.WriteString("  - " + AlertLine(a) + "\n")
	}
	if len(alerts) == len(head) {
		return b.String()
	}
	fmt.Fprintf(&b, "  - %d more", len(alerts)-len(head))
	if names := moreTargets(alerts); len(names) > 0 {
		b.WriteString(", on " + clean(strings.Join(names, ", ")))
	}
	if n := len(alerts) - len(Named(alerts)); n > 0 {
		fmt.Fprintf(&b, ", and %d that are not named here", n)
	}
	return b.String() + "\n"
}

// moreTargets are the targets behind the cut that have no line.
func moreTargets(alerts []model.GroupedAlert) []string {
	var out []string
	lines := map[string]bool{"": true}
	for i, a := range alerts {
		if i >= maxGroupLines && !lines[a.Target] && len(out) < maxGroupNames {
			out = append(out, a.Target)
		}
		lines[a.Target] = true
	}
	return out
}

// Named are the alerts of a list whose targets the text of a group names.
func Named(alerts []model.GroupedAlert) []model.GroupedAlert {
	names := moreTargets(alerts)
	for _, a := range alerts[:min(len(alerts), maxGroupLines)] {
		names = append(names, a.Target)
	}
	return slices.DeleteFunc(slices.Clone(alerts), func(a model.GroupedAlert) bool { return !slices.Contains(names, a.Target) })
}

// Line makes a sentence with names from the cluster safe for a chat.
func Line(s string) string { return clean(s) }

// Label makes a label of an alert safe to repeat.
func Label(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(" _-", r) {
			return r
		}
		return -1
	}, s)
}

// Brief says only what is new about a cause that was answered often enough.
func Brief(cause string, old Answered, unnamed []model.GroupedAlert) string {
	old.Until = time.Time{} // the last pointer said it
	s := clean("Same cause as before: "+cause) + "\n" + old.line()
	if len(unnamed) > 0 {
		s += "\nAlso affected:\n" + strings.TrimRight(alertLines(unnamed), "\n")
	}
	return Visible(s)
}

// AlertLine is one alert of a group. Its name was made safe by the alert
// package, and the scrubber would take a long one for a key.
func AlertLine(a model.GroupedAlert) string {
	s := a.Alert
	if s == "" {
		s = "an alert without a name"
	}
	if a.About != "" {
		s += " (" + a.About + ")"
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
				p("- %s\n", mdEscaper.Replace(AlertLine(a)))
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
	if more := Omitted(g.AnsweredBefore, g.Truncated); more != "" {
		p("\n%s\n", strings.ReplaceAll(more, "\n", "\n\n"))
	}
	return Visible(b.String() + "\n")
}

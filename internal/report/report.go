// Package report renders an investigation for places other than a terminal: a
// pull request, a postmortem, a Slack thread, a PagerDuty note.
//
// These texts leave the machine, so everything taken from the cluster goes
// through the secret scrubber and is escaped. Event messages and commit
// subjects are written by whoever deploys to the cluster. They must not be
// able to ping people, or to pass a link off as part of the report.
package report

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

const (
	maxTimeline = 12
	maxChanges  = 5
	maxEdges    = 8
)

// NotFound says that the target does not exist, or is empty when it does.
func NotFound(res *api.InvestigationResult) string {
	if len(res.EvidenceGaps) > 0 && res.EvidenceGaps[0].Category == model.GapNotFound && res.Incident != nil && res.Incident.Status == model.StatusNoData {
		return res.EvidenceGaps[0].Description
	}
	return ""
}

// Markdown writes the report as GitHub-flavored markdown, in the section order
// of the terminal report.
func Markdown(w io.Writer, res *api.InvestigationResult) error {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	if text := NotFound(res); text != "" {
		if res.Alert != nil {
			p("%s\n\n", esc(Firing(res.Alert)))
		}
		p("**%s**\n", esc(text))
		_, err := io.WriteString(w, b.String())
		return err
	}
	inc := res.Incident
	if inc == nil {
		inc = &model.IncidentSummary{}
	}
	p("## INCIDENT: %s\n\n", code(inc.Target.String()))
	p("| Status | Severity | Confidence |\n|---|---|---|\n| %s | %s | %s |\n", esc(inc.Status), esc(string(inc.Severity)), confidence(inc))

	if lines := AlertLines(res); len(lines) > 0 {
		p("\n### ALERT\n\n")
		for _, l := range lines {
			p("- %s\n", esc(l))
		}
	}
	if top := score.Top(res.Hypotheses); top != nil {
		p("\n### ROOT CAUSE\n\n**%s**\n", esc(top.Claim))
		if who := res.Who; who != nil {
			p("\n**WHO ACTS: %s.** %s\n", esc(who.Label()), esc(who.Reason))
			if text := who.Shared().OwnerText(); text != "" {
				p("\nOwner information: %s\n", esc(text))
			}
			if list := NotVisible(res); len(list) > 0 {
				p("\nNot visible: %s\n", esc(strings.Join(list, ", ")))
			}
		}
		p("\n### EVIDENCE\n\n")
		for _, l := range top.Score.Lines {
			mark := "✓"
			if l.Delta < 0 {
				mark = "✗"
			}
			p("- %s %s (%+.0f)\n", mark, esc(l.Label), l.Delta)
		}
		if n := len(top.Missing); n > 0 {
			p("- ! %d expected piece(s) of evidence missing (%.0f)\n", n, -top.Score.GapPenalty)
		}
	} else if len(inc.Unexplained) > 0 {
		p("\n### ROOT CAUSE\n\n**Unknown.** Something is broken, and the evidence does not say why.\n\n")
		for _, u := range inc.Unexplained {
			p("- %s\n", esc(u))
		}
	} else if inc.Status == model.StatusNoData {
		p("\n**No verdict.** The target could not be read, so this says nothing about its health.\n")
	} else if res.Alert == nil {
		p("\nNothing is wrong as far as the evidence shows.\n")
	}
	if inc.Note != "" {
		p("\n### NOTE\n\n%s\n", esc(inc.Note))
	}

	if len(res.SeenBefore) > 0 {
		p("\n### SEEN BEFORE\n\n")
		for _, s := range res.SeenBefore {
			p("- %s\n", esc(Past(s)))
		}
	}
	if len(res.Dependents) > 0 {
		p("\n### BLAST RADIUS\n\n")
		for _, d := range res.Dependents {
			p("- %s\n", esc(DependentLine(d)))
		}
	}
	if len(res.Changes) > 0 {
		p("\n### WHAT CHANGED\n\n")
		for i, c := range res.Changes {
			if i == maxChanges {
				break
			}
			p("%d. %s: %s\n", i+1, code(c.Resource.String()), esc(c.Description))
		}
	}
	if len(res.Recommendations) > 0 {
		p("\n### RECOMMENDATION\n\n")
		for _, r := range res.Recommendations {
			p("- **%s** (risk: %s). %s\n", esc(r.Action), esc(strings.ToLower(string(r.Risk))), esc(r.Reason))
		}
		if res.Check != "" {
			p("\nHow to check: %s\n", code(res.Check))
		}
		if name := ClusterName(res.Meta); name != "" {
			p("\nCluster: %s\n", esc(name))
		}
	}
	if len(res.EvidenceGaps) > 0 {
		p("\n### EVIDENCE GAPS\n\n")
		for _, g := range res.EvidenceGaps {
			p("- %s\n", esc(g.Description))
		}
	}
	if len(res.Timeline) > 0 {
		p("\n<details><summary>TIMELINE</summary>\n\n| Time (UTC) | Resource | What |\n|---|---|---|\n")
		for i, ev := range res.Timeline {
			if i == maxTimeline {
				p("| … | | %d more |\n", len(res.Timeline)-i)
				break
			}
			o := ev.Observation
			p("| %s | %s | %s |\n", o.Timestamp.UTC().Format("15:04:05"), code(o.Resource.String()), esc(strings.TrimSpace(o.Kind+" "+Reason(o.Payload))))
		}
		p("\n</details>\n")
	}
	if res.Graph != nil && len(res.Graph.Edges) > 0 {
		p("\n<details><summary>RELATIONSHIPS</summary>\n\n")
		for i, e := range res.Graph.Edges {
			if i == maxEdges {
				p("- … %d more\n", len(res.Graph.Edges)-i)
				break
			}
			p("- %s %s %s\n", code(e.From.String()), esc(string(e.Kind)), code(e.To.String()))
		}
		p("\n</details>\n")
	}
	p("\n<sub>KubeTective %s, %d observations. No AI model was used for this verdict.</sub>\n", esc(res.Meta.EngineVersion), len(res.Observations))
	_, err := io.WriteString(w, b.String())
	return err
}

// Plain writes a short plain-text answer for a chat thread or an incident
// note: the alert, the verdict, the strongest evidence, what was not checked,
// and what to do.
func Plain(res *api.InvestigationResult) string {
	inc := res.Incident
	if inc == nil {
		return ""
	}
	var b strings.Builder
	line := func(format string, args ...any) {
		b.WriteString(clean(fmt.Sprintf(format, args...)) + "\n")
	}
	top, missing := score.Top(res.Hypotheses), NotFound(res)
	if res.Alert != nil && !quiet(res) {
		b.WriteString(Firing(res.Alert) + "\n")
	}
	switch {
	case top != nil:
		line("%s: %s", inc.Target, inc.Status)
		label := "Cause"
		if found := foundWhere(res, top); found != "" {
			label = "F" + found[1:]
		}
		line("%s (%s): %s", label, confidence(inc), top.Claim)
		for i, l := range top.Score.Lines {
			if i == 4 {
				break
			}
			mark := "+"
			if l.Delta < 0 {
				mark = "-"
			}
			line("  %s %s", mark, l.Label)
		}
		if who := res.Who; who != nil {
			line("Who acts: %s. %s", who.Label(), who.Reason)
			if text := who.Shared().OwnerText(); text != "" {
				line("Owner: %s", text)
			}
		}
	case len(inc.Unexplained) > 0:
		line("%s: broken, cause unknown", inc.Target)
		for i, u := range inc.Unexplained {
			if i == 4 {
				break
			}
			line("  - %s", u)
		}
	case missing != "":
		line("%s", missing)
	case inc.Status == model.StatusNoData:
		line("%s: no verdict, the target could not be read", inc.Target)
	case res.Alert != nil:
		b.WriteString(AlertLines(res)[0] + "\n")
	default:
		line("%s: no Kubernetes fault found", inc.Target)
	}
	if inc.Note != "" {
		line("Note: %s", inc.Note)
	}
	if n := NotChecked(res); n != "" && missing == "" {
		b.WriteString("Not checked: " + n + "\n")
	}
	if len(res.SeenBefore) > 0 {
		line("Seen before: %s", Past(res.SeenBefore[0]))
	}
	if n := len(res.Dependents); n > 0 {
		line("Blast radius: %d workload(s) call it", n)
	}
	if len(res.Recommendations) > 0 {
		line("Next: %s", res.Recommendations[0].Action)
	}
	if res.Check != "" {
		line("Check: %s", res.Check)
	}
	if name := ClusterName(res.Meta); name != "" {
		line("Cluster: %s", name)
	}
	if id := recordName(res.Meta.RecordID); id != "" {
		line("Record: %s", id)
	}
	return Visible(strings.TrimRight(b.String(), "\n"))
}

// Past describes one earlier incident in a sentence.
func Past(p model.PastIncident) string {
	s := "same cause on " + day(p.At)
	if !p.SameWorkload {
		s = p.Target + " had the same cause on " + day(p.At)
	}
	if p.Resolution != nil {
		return s + ", fixed by: " + p.Resolution.Note
	}
	if p.Tried != nil && p.SameWorkload {
		return s + ", tried before: " + p.Tried.Note + ", and it came back"
	}
	if p.Tried != nil {
		return s + ", tried there: " + p.Tried.Note + ", not known to have helped"
	}
	return s + " (" + p.ID + ", no fix recorded)"
}

func day(t time.Time) string {
	if t.IsZero() {
		return "an unknown date"
	}
	return t.Format("2 Jan 2006")
}

// DependentLine describes one workload in the blast radius.
func DependentLine(d model.Dependent) string {
	state := "healthy so far"
	if d.Failing {
		state = "failing too"
	}
	return fmt.Sprintf("%s calls service %s (%s)", d.Workload, d.Service, state)
}

// Reason is the short label of an observation: its reason, or its phase.
func Reason(p map[string]any) string {
	if r, _ := p["reason"].(string); r != "" {
		return r
	}
	if ph, ok := p["phase"]; ok && ph != nil {
		return fmt.Sprint(ph)
	}
	if m, _ := p["message"].(string); m != "" {
		if sha, _ := p["sha"].(string); sha != "" {
			return m
		}
	}
	return ""
}

func confidence(inc *model.IncidentSummary) string {
	if inc.Confidence <= 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.0f%%", inc.Confidence*100)
}

var (
	plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	// The AWS CLI and gcloud put the account or the project in front of the name.
	cloudName = regexp.MustCompile(`^(?:arn:[^:]+:eks:[^:]*:[^:]*:cluster/|gke_[^_]+_[^_]+_)([A-Za-z0-9][A-Za-z0-9.-]*)$`)
)

// ClusterName is the name for a text that leaves the machine, or empty. An id
// that the user set is what they want to show. A context name can hold a user, an
// account, a project or an address, so only a plain word is taken from it.
func ClusterName(meta model.ResultMeta) string {
	if !meta.ClusterByContext {
		return meta.Cluster
	}
	if m := cloudName.FindStringSubmatch(meta.Cluster); m != nil {
		return m[1]
	}
	if plainName.MatchString(meta.Cluster) && !strings.HasPrefix(meta.Cluster, "gke_") {
		return meta.Cluster
	}
	return ""
}

// Visible drops the characters that a terminal or a chat acts on instead of
// showing: escape sequences, and marks that turn the text around.
func Visible(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)) {
			return -1
		}
		return r
	}, s)
}

// clean scrubs secrets and folds the text to one line.
func clean(s string) string {
	indent := s[:len(s)-len(strings.TrimLeft(s, " "))]
	return indent + Visible(strings.Join(strings.Fields(redact.Scrub(s)), " "))
}

var mdEscaper = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`,
	"|", `\|`, "<", "&lt;", ">", "&gt;", "~", `\~`,
	// A zero-width space keeps a name from pinging someone and an issue
	// number from linking one.
	"@", "@\u200b", "#", "#\u200b",
)

// Escape makes cluster text safe inside markdown.
func Escape(s string) string { return esc(s) }

func esc(s string) string { return mdEscaper.Replace(clean(s)) }

// code wraps a resource name. Kubernetes names hold no backticks, but a record
// can come from anywhere.
func code(s string) string {
	return "`" + strings.NewReplacer("`", "'", "|", "/").Replace(clean(s)) + "`"
}

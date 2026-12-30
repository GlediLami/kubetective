package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/llm"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

const (
	shortWidth = 80
	shortFacts = 4
	maxFact    = 150 // runes, about two lines
)

// renderShort writes the default report: the cause, who acts, the strongest
// facts, the next step, how to check it and what was not checked.
func renderShort(w io.Writer, res *api.InvestigationResult, explanation *llm.Explanation) error {
	var b strings.Builder
	if err := writeShort(&b, res, explanation); err != nil {
		return err
	}
	_, err := io.WriteString(w, report.Visible(b.String()))
	return err
}

func writeShort(w io.Writer, res *api.InvestigationResult, explanation *llm.Explanation) error {
	inc := res.Incident
	if text := report.NotFound(res); text != "" || inc == nil {
		return renderText(w, res, explanation)
	}
	say := func(indent, format string, args ...any) {
		fmt.Fprintln(w, wrap(fmt.Sprintf(format, args...), indent))
	}
	head := fmt.Sprintf("%s: %s, %s", inc.Target, inc.Status, strings.ToLower(string(inc.Severity)))
	if inc.Confidence > 0 {
		head += fmt.Sprintf(", %.0f%%", inc.Confidence*100)
	}
	say("  ", "%s", head)
	if res.Alert != nil {
		for _, l := range report.AlertLines(res) {
			if !strings.HasPrefix(l, "Not checked: ") { // it has its own line below
				say("  ", "%s", l)
			}
		}
	}
	fmt.Fprintln(w)

	top := topHypothesis(res)
	switch {
	case top != nil:
		say("  ", "CAUSE: %s", top.Claim)
		if inc.Note != "" {
			say("  ", "NOTE: %s.", strings.TrimSuffix(inc.Note, "."))
		}
	case len(inc.Unexplained) > 0:
		say("  ", "CAUSE: Unknown. Something is broken, and the evidence does not say why.")
	case inc.Status == model.StatusNoData:
		say("  ", "NO VERDICT: the target could not be read, so this says nothing about its health.")
	case inc.Note != "":
		say("  ", "NOTE: %s.", strings.TrimSuffix(inc.Note, "."))
	default:
		say("  ", "Nothing wrong was found.")
	}
	if who := res.Who; who != nil && inc.Status != model.StatusNoData {
		say("  ", "WHO ACTS: %s. %s", who.Label(), who.Reason)
		if text := who.OwnerText(); text != "" {
			say("  ", "OWNER: %s", text)
		}
	}
	if facts := report.Facts(res, shortFacts); len(facts) > 0 {
		fmt.Fprintln(w, "FACTS:")
		for _, l := range facts {
			mark := "+"
			if l.Delta < 0 {
				mark = "-"
			}
			say("    ", "  %s %s", mark, analyze.ShortMessage(l.Label, maxFact))
		}
	} else if len(inc.Unexplained) > 0 {
		fmt.Fprintln(w, "FACTS:")
		for i, u := range inc.Unexplained {
			if i == shortFacts {
				say("    ", "  and %d more", len(inc.Unexplained)-i)
				break
			}
			say("    ", "  + %s", analyze.ShortMessage(u, maxFact))
		}
	}
	for _, hint := range report.Hints(res) {
		say("  ", "HINT: %s", hint)
	}
	if len(res.SeenBefore) > 0 {
		say("  ", "SEEN BEFORE: %s", report.Past(res.SeenBefore[0]))
	}
	if n := len(res.Dependents); n > 0 {
		say("  ", "BLAST RADIUS: %d workload(s) call it", n)
	}
	if len(res.Recommendations) > 0 {
		say("  ", "NEXT: %s", res.Recommendations[0].Action)
	}
	if res.Check != "" {
		fmt.Fprintf(w, "CHECK: %s\n", res.Check) // one line, so it can be copied
	}
	if text := report.NotSeen(res); text != "" {
		say("  ", "NOT CHECKED: %s", text)
	}
	renderExplanation(w, explanation)
	if id := report.RecordName(res); id != "" {
		if strings.HasPrefix(id, "incident-") {
			fmt.Fprintf(w, "RECORD: %s\n", id)
		} else { // a file from somewhere else, not one of the store
			id = res.Meta.RecordID
		}
		fmt.Fprintf(w, "All the evidence: kubetective replay %s --details\n", id)
	}
	return nil
}

// wrap breaks a text at the width of a terminal. A word that is longer, such as
// an image, stays whole.
func wrap(s, indent string) string {
	lead := s[:len(s)-len(strings.TrimLeft(s, " "))]
	var b strings.Builder
	line := lead
	for i, word := range strings.Fields(s) {
		switch {
		case i == 0:
			line += word
		case len([]rune(line))+1+len([]rune(word)) > shortWidth:
			b.WriteString(line + "\n")
			line = indent + word
		default:
			line += " " + word
		}
	}
	return b.String() + line
}

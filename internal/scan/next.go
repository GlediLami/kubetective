package scan

import (
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/pkg/api"
)

// setNext takes over the next step of the investigation. A channel gets it without
// what comes out of a log, see WithoutLogs.
func (it *Item) setNext(res *api.InvestigationResult, top *model.Hypothesis) {
	if len(res.Recommendations) == 0 {
		return
	}
	it.Next = redact.Scrub(res.Recommendations[0].Action)
	it.nextNoLog = it.Next
	for _, l := range top.Score.Lines {
		if _, quote, ok := strings.Cut(redact.Scrub(l.Label), "log: "); l.Log && ok && quote != "" {
			it.nextNoLog = strings.ReplaceAll(it.nextNoLog, ": "+quote, "")
		}
	}
	if quotes(it.nextNoLog, top.Claim, top.WithoutLog()) {
		it.nextNoLog = "read the log of " + it.pod.Kind + "/" + it.pod.Name + ", and fix what it names"
	}
}

var wordRE = regexp.MustCompile(`[\w./:-]{4,}`)

// quotes reports whether a step repeats a word that only the claim with log text has.
func quotes(step, claim, noLog string) bool {
	if claim == noLog {
		return false
	}
	for _, w := range wordRE.FindAllString(claim, -1) {
		if !strings.Contains(noLog, w) && strings.Contains(step, w) {
			return true
		}
	}
	return false
}

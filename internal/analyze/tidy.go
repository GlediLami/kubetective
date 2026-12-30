package analyze

import (
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

var (
	emptyParenRE = regexp.MustCompile(` \(\s*\)`)
	hollowEndRE  = regexp.MustCompile(`:\s*(\)|\.(?:\s|$)|$)`)
)

// Tidy takes out the place for a reason that the API left empty, so that no sentence ends
// with "because:". What is in quotes stays as it is.
func Tidy(s string) string {
	parts := strings.Split(s, `"`)
	for i := range parts {
		if i%2 == 1 {
			continue
		}
		parts[i] = emptyParenRE.ReplaceAllString(parts[i], "")
		if i == len(parts)-1 {
			parts[i] = hollowEndRE.ReplaceAllString(parts[i], "$1")
		}
	}
	return strings.TrimSpace(strings.Join(parts, `"`))
}

// TidyAll does that for the claims and the lines of the score.
func TidyAll(hypotheses []model.Hypothesis) {
	for i := range hypotheses {
		h := &hypotheses[i]
		h.Claim, h.ClaimNoLog = Tidy(h.Claim), Tidy(h.ClaimNoLog)
		if h.Score == nil {
			continue
		}
		for j := range h.Score.Lines {
			h.Score.Lines[j].Label = Tidy(h.Score.Lines[j].Label)
		}
	}
}

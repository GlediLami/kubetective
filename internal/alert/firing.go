package alert

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
)

// maxAlertName is how much of an alert name is shown. A PagerDuty title can be
// a whole paragraph.
const maxAlertName = 80

// Firing describes the alert for the report, or returns nil for a Slack
// command: a person asked, and nothing fired.
func (p *Payload) Firing() *model.FiringAlert {
	if p.Kind == Slack {
		return nil
	}
	return &model.FiringAlert{Name: displayName(p.AlertName), Provider: string(p.Kind)}
}

// identifier is the usual form of a rule name. The scrubber takes a long one
// for a key, so these skip it.
var identifier = regexp.MustCompile(`^[A-Za-z_]+$`)

// displayName makes a name from a payload safe to repeat in a chat, a note and
// a terminal. Whoever can raise an alert chooses it, so only letters, digits
// and a few signs that no channel gives a meaning are kept.
func displayName(s string) string {
	if !identifier.MatchString(s) {
		s = redact.Scrub(s)
	}
	runes := []rune(s)
	var b strings.Builder
	for i, r := range runes {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), unicode.IsMark(r), strings.ContainsRune("_-/:%=+,()", r):
			b.WriteRune(r)
		// A dot in front of a letter can make a link out of "evil.example".
		case r == '.' && (i+1 == len(runes) || !unicode.IsLetter(runes[i+1])):
			b.WriteRune(r)
		// As in "CPU > 90%". Anywhere else it can end a tag.
		case r == '>' && i > 0 && runes[i-1] == ' ' && i+1 < len(runes) && strings.ContainsRune(" =0123456789", runes[i+1]):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	out := []rune(strings.Join(strings.Fields(b.String()), " "))
	if len(out) > maxAlertName {
		return strings.TrimSpace(string(out[:maxAlertName-1])) + "…"
	}
	return string(out)
}

// Display is the name of an alert, safe to repeat in a chat.
func (s Single) Display() string { return displayName(s.Name) }

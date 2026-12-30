package changes

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/collect"
)

// lost are events that Kubernetes keeps only as a number.
type lost struct {
	n             int
	after, before time.Time
	text          string // of the ones that all had the same text
}

// told are the times at which an event certainly happened with its text, and the ones
// that are lost. Kubernetes counts equal events in one object, which has the first and
// the last time. When there were many different ones, it combines the later ones, and
// only the last text is there.
func told(e *corev1.Event) (message string, at []time.Time, more lost) {
	message, combined := collect.EventMessage(e.Message)
	last, first := eventTime(e), e.FirstTimestamp.Time
	at, n := []time.Time{last}, int(e.Count)-1
	if n < 1 || first.IsZero() || first.After(last) {
		return message, at, lost{}
	}
	if !combined {
		at, n = append(at, first), n-1
		more.text = message
	}
	more.n, more.after, more.before = n, first, last
	return message, at, more
}

// miss names the lost events of an object that can be in the window.
func (r *run) miss(object, what string, list []lost) {
	for _, l := range list {
		if l.n < 1 || l.after.After(r.to) || l.before.Before(r.from) {
			continue
		}
		after, before := l.after.UTC(), l.before.UTC()
		text := fmt.Sprintf("%d more %s. Kubernetes combined them with a later one, and only that one has its text", l.n, what)
		if l.text != "" {
			text = fmt.Sprintf("%d more %s with the text of another one: %s", l.n, what, l.text)
		}
		r.res.Undated = append(r.res.Undated, Undated{Object: object, Text: short(text), After: &after, Before: &before})
	}
}

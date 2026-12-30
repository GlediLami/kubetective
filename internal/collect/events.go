package collect

import "strings"

const combinedPrefix = "(combined from similar events): "

// EventMessage is the message of an event as its sender wrote it. After about ten
// similar events with different texts Kubernetes keeps one for all later ones. It has
// the text and the time of the last one, behind a prefix, and counts the others.
func EventMessage(message string) (text string, combined bool) {
	return strings.CutPrefix(message, combinedPrefix)
}

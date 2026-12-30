package scan

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/GlediLami/kubetective/internal/redact"
)

// Many operators write no conditions. They write one word: Failed, UpdateFailed or
// "error". The fields are those of Percona, Zalando, Velero, Argo Workflows, KubeVirt,
// the MongoDB operator and Elastic.
var (
	phaseFields   = []string{"phase", "state", "status", "health", "PostgresClusterStatus"}
	messageFields = []string{"message", "reason", "error", "errorMessage", "failureMessage", "failureReason", "statusMessage", "lastError"}
	endFields     = []string{"finishedAt", "completionTime", "completionTimestamp", "endTime"}
)

// runAge is how long the failure of an object that runs once is news. After that it
// is history, like the failed run of a Job.
const runAge = 24 * time.Hour

var (
	camelRE = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	splitRE = regexp.MustCompile(`[^A-Za-z]+`)
)

var failWords = map[string]bool{"failed": true, "error": true, "errored": true, "failure": true, "faulted": true, "crashed": true, "crashloopbackoff": true}

// passedWords turn the meaning around, such as NoError or RecoveringFromFailure.
var passedWords = map[string]bool{"no": true, "not": true, "without": true, "recovering": true, "recovered": true, "retrying": true, "over": true, "from": true,
	"on": true, "ignore": true, "tolerate": true, "tolerates": true, "allow": true}

// wordsOf splits UpdateFailed into update and failed.
func wordsOf(name string) []string {
	return strings.Fields(strings.ToLower(splitRE.ReplaceAllString(camelRE.ReplaceAllString(name, "$1 $2"), " ")))
}

// failedPhase reports a phase that clearly means a failure. A failure word counts at
// the start or at the end, as a word of its own.
func failedPhase(phase string) bool {
	if phase == "CrashLoopBackOff" {
		return true
	}
	words := wordsOf(phase)
	if len(words) == 0 || slices.ContainsFunc(words, func(w string) bool { return passedWords[w] }) {
		return false
	}
	return failWords[words[0]] || failWords[words[len(words)-1]]
}

// judgePhase is for an object whose conditions say nothing.
func (c Conditions) judgePhase(u *unstructured.Unstructured, now time.Time) (verdictOf, fault) {
	status, _, _ := unstructured.NestedMap(u.Object, "status")
	for _, field := range phaseFields {
		phase, _ := status[field].(string)
		if !failedPhase(phase) && !(field == "health" && strings.EqualFold(phase, "red")) || c.skips(u.GetKind(), field) {
			continue
		}
		f := fault{typ: field, status: phase, reason: strings.Join(strings.Fields(phase), " "), message: redact.Credentials(messageOf(status, phase))}
		for _, end := range endFields {
			s, _ := status[end].(string)
			if at, err := time.Parse(time.RFC3339, s); err == nil {
				if f.since = at; now.Sub(at) > runAge {
					return silent, fault{}
				}
				return bad, f // it ran once, so waiting does not help
			}
		}
		if now.Sub(u.GetCreationTimestamp().Time) < c.grace() {
			return young, f
		}
		return bad, f
	}
	return silent, fault{}
}

func messageOf(status map[string]any, phase string) string {
	for _, k := range messageFields {
		switch v := status[k].(type) {
		case string:
			if v != "" && v != phase {
				return v
			}
		case []any: // Percona writes a list
			var parts []string
			for _, x := range v {
				if s, _ := x.(string); s != "" {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "; ")
			}
		}
	}
	return ""
}

// skips reports a field that the settings say to ignore: phase, or Broker/phase.
func (c Conditions) skips(kind, field string) bool {
	for k, v := range c.Bad {
		if strings.EqualFold(v, "ignore") && (strings.EqualFold(k, field) || strings.EqualFold(k, kind+"/"+field)) {
			return true
		}
	}
	return false
}

package recommend

import (
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/who"
	"github.com/GlediLami/kubetective/pkg/api"
)

// Somebody acts on the next step alone, so it has to say on which object. "The pod" is
// not one.

var (
	vagueRE = regexp.MustCompile(` in the pods?\b| (?:the|this) workload\b`)
	jobRE   = regexp.MustCompile(`\bthe Job\b`)
	// openRE matches an advice that has a place for the name.
	openRE = regexp.MustCompile(`^fix the image name or tag|^fix what the log|\bthe (?:(?:liveness|readiness|startup) )?probe\b`)
	// namedRE matches kind/name, Kind name, and a command, which always has a name.
	namedRE = regexp.MustCompile(`(?:^|\s)[a-z]+/[\w.-]+|\b(?:ConfigMap|Secret|Service|ServiceAccount|NetworkPolicy|Gateway|Certificate|StorageClass|PriorityClass|PodDisruptionBudget) [a-z0-9]|\b(?:kubectl|kubetective) `)
)

// nameObject puts the workload into an advice that does not have one. Causes in the node
// or in the cluster have none that somebody should change.
func nameObject(res *api.InvestigationResult, h *model.Hypothesis, action string) string {
	switch h.Category {
	case model.CatDNS, model.CatNode, model.CatNodeDown, model.CatFailedUpdate, model.CatUpdateWaiting:
		return action
	}
	at := workloadOf(res, who.Subject(res, h))
	if at.Name == "" || at.Kind == "namespace" {
		return action
	}
	owner := analyze.Workload(res.Observations, at)
	// What follows a quote is a line of a log or a message.
	own, quoted, _ := strings.Cut(action, `"`)
	if len(own) < len(action) {
		quoted = `"` + quoted
	}
	own = vagueRE.ReplaceAllStringFunc(own, func(s string) string {
		if strings.HasPrefix(s, " in") {
			return " in " + owner
		}
		return " " + owner
	})
	if at.Kind == "job" && !namedRE.MatchString(own) {
		own = jobRE.ReplaceAllString(own, owner)
	}
	if at := openRE.FindStringIndex(own); at != nil && !namedRE.MatchString(own) {
		own = own[:at[1]] + " of " + owner + own[at[1]:]
	}
	action = own + quoted
	if namedRE.MatchString(own) || strings.Contains(action, owner) || strings.Contains(action, at.String()) {
		return action
	}
	return strings.TrimSuffix(action, ".") + ". It is about " + owner
}

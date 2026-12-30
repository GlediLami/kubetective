package gitops

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

// lastingClasses are the failures that a retry repeats word for word: somebody has
// to change the update, its source or a rule. A timeout, a health check, a source
// that does not answer or a webhook that is down can pass.
var lastingClasses = []analyze.UpdateClass{
	analyze.UpdateNotFound, analyze.UpdateValues, analyze.UpdateDecrypt, analyze.UpdateInvalid, analyze.UpdateImmutable,
	analyze.UpdateForbidden, analyze.UpdateProject, analyze.UpdatePolicy, analyze.UpdateTest,
}

// lasting reports a failure that does not go away by itself, so nobody has to wait
// to be sure of it.
func (u Update) lasting(now time.Time) bool {
	if u.State != StateFailed || u.obj == nil {
		return false
	}
	conds := condsOf(u.obj)
	if u.Ref.Kind == "application" {
		// Argo CD does not try the same revision again after a sync that ended.
		phase := nestedString(u.obj, "status", "operationState", "phase")
		if strings.HasPrefix(u.Reason, "Sync") && (phase == "Failed" || phase == "Error") {
			return true
		}
	} else if conds["Remediated"].status == "True" || conds["Stalled"].status == "True" {
		return true // it was rolled back, or Flux gave up
	}
	f := analyze.FailedUpdate(u.Fact(now))
	return slices.Contains(lastingClasses, f.Class) || f.Class == analyze.UpdateBuild && (f.Named || u.Reason == "BuildFailed")
}

// Hook is an object that an update started and that failed, so the update failed.
type Hook struct {
	Ref model.ResourceRef
	// When is the type, such as PreSync or pre-upgrade.
	When string
}

// syncFaults adds the objects that failed to the message of a sync, and returns the
// hooks. "One or more synchronization tasks completed unsuccessfully" names none.
func syncFaults(u *unstructured.Unstructured, message string) (string, []Hook) {
	const most = 3
	list, _, _ := unstructured.NestedSlice(u.Object, "status", "operationState", "syncResult", "resources")
	var hooks []Hook
	n := 0
	for _, x := range list {
		r, _ := x.(map[string]any)
		phase, when := str(r, "hookPhase"), str(r, "hookType")
		hook := when != "" && (phase == "Failed" || phase == "Error")
		if !hook && str(r, "status") != "SyncFailed" {
			continue
		}
		if hook {
			hooks = append(hooks, Hook{model.ResourceRef{Kind: strings.ToLower(str(r, "kind")), Namespace: str(r, "namespace"), Name: str(r, "name")}, when})
			when += " hook "
		}
		said := str(r, "message")
		if n == most || said != "" && strings.Contains(message, said) {
			continue
		}
		n++
		message = strings.TrimRight(message, ". ") + fmt.Sprintf(". %s%s/%s/%s: %s", when, str(r, "kind"), str(r, "namespace"), str(r, "name"), said)
	}
	return message, hooks
}

// helmHookRE reads "pre-upgrade hooks failed: 1 error occurred: * job migrate failed: BackoffLimitExceeded".
var helmHookRE = regexp.MustCompile(`(?s)\b((?:pre|post)-(?:install|upgrade|rollback|delete)) hooks? failed:.*?\bjob ([a-z0-9][a-z0-9.-]*) failed`)

func helmHooks(u *unstructured.Unstructured, message string) []Hook {
	m := helmHookRE.FindStringSubmatch(message)
	if m == nil {
		return nil
	}
	ns, _ := release(u)
	return []Hook{{model.ResourceRef{Kind: "job", Namespace: ns, Name: m[2]}, m[1]}}
}

package gitops

import (
	"regexp"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/GlediLami/kubetective/internal/model"
)

// What the controller says about one GitOps object, or about its source.
const (
	StateOK        = "ok"
	StateFailed    = "failed"
	StateWaiting   = "waiting"     // for another object, in dependsOn
	StateOutOfSync = "out-of-sync" // automated sync is on, and does not sync. A sync window can be the reason
	StateDegraded  = "degraded"    // synced, and something in it is not healthy
	StateDrifted   = "drifted"     // differs from Git, and nobody told it to sync that
	StateSuspended = "suspended"
	// StateProgressing is an update that goes in right now, and waits for something
	// in it. It is no failure, and no proof that all is well.
	StateProgressing = "progressing"
)

const (
	// updateGrace is how long an update may fail before a scan reports it. Flux
	// and Argo CD try again within minutes, and most failures end there.
	updateGrace = 5 * time.Minute
	// syncGrace is for a sync that waits or that does not start. Argo CD waits
	// for healthy resources without an end.
	syncGrace = 30 * time.Minute
)

// Update is the state of a GitOps object.
type Update struct {
	Ref             model.ResourceRef
	State           string
	Reason, Message string
	Since           time.Time // when it began to fail, zero when nothing says so
	Revision        string    // the one that was tried last
	Applied         string    // the last one that went in
	Source          model.ResourceRef
	WaitsFor        model.ResourceRef
	// LastSync is when the last sync of an out-of-sync app ended. It differs from
	// Git since some time after that, and nothing says since when exactly.
	LastSync time.Time
	// Hooks are what the update started and what failed, so the update failed too.
	Hooks []Hook

	grace time.Duration
	obj   *unstructured.Unstructured
}

// Overdue reports an update that is broken for longer than a retry takes, or in a
// way that no retry repairs.
func (u Update) Overdue(now time.Time) bool {
	return u.Broken() && (u.Since.IsZero() || now.Sub(u.Since) >= u.grace || u.lasting(now))
}

// Broken reports an update that did not go through.
func (u Update) Broken() bool {
	return u.State == StateFailed || u.State == StateWaiting
}

// inspect reads the state out of any of the update kinds.
func inspect(u *unstructured.Unstructured, now time.Time) Update {
	out := Update{Ref: refOf(u), State: StateOK, grace: updateGrace, obj: u}
	if u.GetDeletionTimestamp() != nil {
		return out
	}
	switch out.Ref.Kind {
	case "application":
		inspectApp(u, now, &out)
	case "kustomization", "helmrelease":
		inspectFlux(u, now, &out)
	default:
		inspectSource(u, &out)
	}
	return out
}

func refOf(u *unstructured.Unstructured) model.ResourceRef {
	return model.ResourceRef{Kind: strings.ToLower(u.GetKind()), Namespace: u.GetNamespace(), Name: u.GetName()}
}

type cond struct {
	status, reason, message string
	since                   time.Time
}

func condsOf(u *unstructured.Unstructured) map[string]cond {
	out := map[string]cond{}
	list, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, x := range list {
		m, _ := x.(map[string]any)
		out[str(m, "type")] = cond{str(m, "status"), str(m, "reason"), str(m, "message"), at(str(m, "lastTransitionTime"))}
	}
	return out
}

func at(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// earliest skips the times that nobody wrote down.
func earliest(times ...time.Time) time.Time {
	var out time.Time
	for _, t := range times {
		if !t.IsZero() && (out.IsZero() || t.Before(out)) {
			out = t
		}
	}
	return out
}

func suspended(u *unstructured.Unstructured) bool {
	on, _, _ := unstructured.NestedBool(u.Object, "spec", "suspend")
	return on
}

var (
	failedRuns = []string{"ReconciliationFailed", "PruneFailed", "HealthCheckFailed"}
	// dependencyRE reads "dependency 'flux-system/db' is not ready".
	dependencyRE = regexp.MustCompile(`dependency '(?:([^'/]+)/)?([^'/]+)'`)
	// waitReasons are the failures that begin in another object.
	waitReasons = []string{"DependencyNotReady"}
)

// inspectFlux reads a Kustomization or a HelmRelease.
//
// The time of the Ready condition alone is no use. Flux sets Ready to Unknown at
// the start of each try and back to False at the end, so it looks minutes old
// after days of failing. The history and the conditions that no retry touches
// say more.
func inspectFlux(u *unstructured.Unstructured, now time.Time, out *Update) {
	conds := condsOf(u)
	ready, stalled, released := conds["Ready"], conds["Stalled"], conds["Released"]
	out.Revision = nestedString(u, "status", "lastAttemptedRevision")
	out.Applied = nestedString(u, "status", "lastAppliedRevision")
	out.Source = sourceOf(u)
	history := runsOf(u)
	if out.Ref.Kind == "helmrelease" {
		out.Applied = deployedChart(u)
	}
	switch {
	case suspended(u):
		out.State = StateSuspended
		return
	case len(conds) == 0:
		// No controller has looked at it.
		out.State, out.Reason, out.Since = StateFailed, "NotSeen", u.GetCreationTimestamp().Time
		return
	case ready.reason == "HealthCheckCanceled": // a newer revision took over
		return
	case ready.status == "False":
		out.Reason, out.Message = ready.reason, ready.message
		out.Since = ready.since
	case stalled.status == "True":
		out.Reason, out.Message = stalled.reason, stalled.message
	case ready.status != "True" && released.status == "False":
		out.Reason, out.Message = released.reason, released.message
	case ready.status != "True" && history.failing:
		out.Reason = history.reason
	case ready.status == "Unknown" && strings.HasPrefix(ready.message, "Running "): // health checks, or an action of Helm
		if out.Ref.Kind == "kustomization" && out.Revision != "" && out.Revision == out.Applied {
			return // the health check of each interval, nothing new goes in
		}
		out.State, out.Message, out.Since = StateProgressing, ready.message, ready.since
		return
	default:
		return
	}
	out.State = StateFailed
	if released.status == "False" && (stalled.status == "True" || conds["Remediated"].status == "True" || out.Reason == "RetriesExceeded") {
		// "Failed to upgrade after 1 attempt(s)" says nothing, and "Helm rollback
		// succeeded" sounds like good news. This says what is wrong.
		out.Reason, out.Message = released.reason, released.message
	}
	out.Hooks = helmHooks(u, out.Message)
	if slices.Contains(waitReasons, out.Reason) {
		out.State = StateWaiting
		if m := dependencyRE.FindStringSubmatch(out.Message); m != nil {
			out.WaitsFor = model.ResourceRef{Kind: out.Ref.Kind, Namespace: m[1], Name: m[2]}
			if m[1] == "" {
				out.WaitsFor.Namespace = out.Ref.Namespace
			}
		}
	}
	if released.status == "False" {
		out.Since = earliest(out.Since, released.since)
	}
	if stalled.status == "True" {
		out.Since = earliest(out.Since, stalled.since)
	}
	switch {
	case history.failing:
		out.Since = earliest(out.Since, history.since)
	case !history.success.IsZero():
		// It failed at the next interval at the latest.
		if d, err := time.ParseDuration(nestedString(u, "spec", "interval")); err == nil {
			out.Since = earliest(out.Since, history.success.Add(d))
		}
	case out.Applied == "":
		out.Since = u.GetCreationTimestamp().Time // it never worked
	}
}

type runs struct {
	failing        bool
	reason         string
	since, success time.Time
}

// runsOf reads the history of a Kustomization. It has one entry for each pair of
// manifests and result, and an entry that comes back keeps its first time.
func runsOf(u *unstructured.Unstructured) runs {
	var r runs
	if u.GetKind() != "Kustomization" {
		return r
	}
	list, _, _ := unstructured.NestedSlice(u.Object, "status", "history")
	var newest time.Time
	for _, x := range list {
		h, _ := x.(map[string]any)
		last := at(str(h, "lastReconciled"))
		failed := slices.Contains(failedRuns, str(h, "lastReconciledStatus"))
		if last.After(newest) {
			newest, r.failing, r.reason = last, failed, str(h, "lastReconciledStatus")
		}
		if failed {
			r.since = earliest(r.since, at(str(h, "firstReconciled")))
		} else if last.After(r.success) {
			r.success = last
		}
	}
	if r.success.After(r.since) {
		r.since = r.success
	}
	return r
}

// deployedChart is the chart version of the release that runs.
func deployedChart(u *unstructured.Unstructured) string {
	list, _, _ := unstructured.NestedSlice(u.Object, "status", "history")
	for _, x := range list {
		if h, _ := x.(map[string]any); str(h, "status") == "deployed" {
			return str(h, "chartVersion")
		}
	}
	return ""
}

// sourceOf is what a Flux object takes its manifests or its chart from.
func sourceOf(u *unstructured.Unstructured) model.ResourceRef {
	for _, path := range [][]string{{"spec", "sourceRef"}, {"spec", "chartRef"}, {"spec", "chart", "spec", "sourceRef"}} {
		m, found, _ := unstructured.NestedMap(u.Object, path...)
		if !found {
			continue
		}
		ref := model.ResourceRef{Kind: strings.ToLower(str(m, "kind")), Namespace: str(m, "namespace"), Name: str(m, "name")}
		if ref.Namespace == "" {
			ref.Namespace = u.GetNamespace()
		}
		return ref
	}
	return model.ResourceRef{}
}

// chartOf is the HelmChart that Flux made for a HelmRelease.
func chartOf(u *unstructured.Unstructured) model.ResourceRef {
	ns, name, ok := strings.Cut(nestedString(u, "status", "helmChart"), "/")
	if !ok {
		return model.ResourceRef{}
	}
	return model.ResourceRef{Kind: "helmchart", Namespace: ns, Name: name}
}

// inspectSource reads a source. One that fails keeps its last artifact, so
// everything that uses it stays ready on the old revision.
func inspectSource(u *unstructured.Unstructured, out *Update) {
	conds := condsOf(u)
	out.Applied = nestedString(u, "status", "artifact", "revision")
	out.Source = sourceOf(u)
	if suspended(u) {
		out.State = StateSuspended
		return
	}
	for _, typ := range []string{"FetchFailed", "BuildFailed", "StorageOperationFailed", "Stalled"} {
		c := conds[typ]
		if c.status != "True" {
			continue
		}
		if out.State != StateFailed {
			out.State, out.Reason, out.Message = StateFailed, c.reason, c.message
		}
		out.Since = earliest(out.Since, c.since)
	}
	if ready := conds["Ready"]; ready.status == "False" {
		if out.State != StateFailed {
			out.State, out.Reason, out.Message = StateFailed, ready.reason, ready.message
		}
		out.Since = earliest(out.Since, ready.since)
	}
}

// appErrors are the conditions of an Application that are errors. All others end
// in Warning, and a warning is no failed update.
var appErrors = []string{"InvalidSpecError", "ComparisonError", "SyncError", "UnknownError"}

// inspectApp reads an Argo CD Application.
func inspectApp(u *unstructured.Unstructured, now time.Time, out *Update) {
	conds := condsOf(u)
	sync := nestedString(u, "status", "sync", "status")
	wanted := revisions(u, "status", "sync")
	phase, message := nestedString(u, "status", "operationState", "phase"), nestedString(u, "status", "operationState", "message")
	started, finished := at(nestedString(u, "status", "operationState", "startedAt")), at(nestedString(u, "status", "operationState", "finishedAt"))
	tried := revisions(u, "status", "operationState", "syncResult")
	if phase == "Failed" || phase == "Error" || phase == "Running" {
		message, out.Hooks = syncFaults(u, message)
	}
	retries, _, _ := unstructured.NestedInt64(u.Object, "status", "operationState", "retryCount")
	dry, _, _ := unstructured.NestedBool(u.Object, "status", "operationState", "operation", "sync", "dryRun")
	out.Revision, out.Applied = wanted, lastDeployed(u)
	if tried != "" && phase != "Succeeded" {
		out.Revision = tried
	}

	if u.GetAnnotations()["argocd.argoproj.io/skip-reconcile"] == "true" {
		out.State = StateSuspended
		return
	}
	for _, typ := range appErrors {
		if c, ok := conds[typ]; ok {
			out.State, out.Reason, out.Message, out.Since = StateFailed, typ, c.message, c.since
			if typ == "SyncError" && phase != "Succeeded" && !finished.IsZero() {
				out.Message, out.Since = message, earliest(c.since, finished)
			}
			return
		}
	}
	switch {
	case dry:
	case phase == "Failed" || phase == "Error":
		if sync == "Synced" && wanted != tried {
			break // the next one went in
		}
		out.State, out.Reason, out.Message, out.Since = StateFailed, "Sync"+phase, message, finished
		return
	case phase == "Running" && retries > 0:
		out.State, out.Reason, out.Message, out.Since = StateFailed, "SyncRetrying", message, started
		return
	case phase == "Running" && strings.HasPrefix(message, "waiting for") && now.Sub(started) >= syncGrace:
		out.State, out.Reason, out.Message, out.Since = StateFailed, "SyncWaiting", message, started
		return
	case phase == "Running":
		out.State, out.Message, out.Since = StateProgressing, message, started
		return
	}
	_, busy, _ := unstructured.NestedMap(u.Object, "operation")
	switch {
	case nestedString(u, "status", "health", "status") == "Degraded":
		out.State, out.Reason, out.Message = StateDegraded, "Degraded", nestedString(u, "status", "health", "message")
		out.Since = at(nestedString(u, "status", "health", "lastTransitionTime"))
	case sync == "OutOfSync" && automated(u) && !busy && !paused(conds) && wanted != tried && !finished.IsZero() && now.Sub(finished) >= syncGrace && !onlyPrune(u):
		// Argo CD starts an automated sync in the same step in which it finds the
		// difference. A sync window of the project can stop that, and then it is how
		// somebody wants it. The windows are not read, so this is no fault.
		out.State, out.Reason, out.LastSync = StateOutOfSync, "OutOfSync", finished
	case sync == "OutOfSync" && !busy:
		out.State, out.Reason = StateDrifted, "OutOfSync"
	}
}

func automated(u *unstructured.Unstructured) bool {
	a, found, _ := unstructured.NestedMap(u.Object, "spec", "syncPolicy", "automated")
	return found && a["enabled"] != false
}

// paused reports automated sync that waits because of a rollback.
func paused(conds map[string]cond) bool {
	_, ok := conds["AutoSyncPausedWarning"]
	return ok
}

// onlyPrune reports an app whose only difference is what it may not delete.
func onlyPrune(u *unstructured.Unstructured) bool {
	list, _, _ := unstructured.NestedSlice(u.Object, "status", "resources")
	prune := false
	for _, x := range list {
		r, _ := x.(map[string]any)
		if str(r, "status") != "OutOfSync" {
			continue
		}
		if prune, _ = r["requiresPruning"].(bool); !prune {
			return false
		}
	}
	return prune
}

// revisions joins the revisions of an app with several sources.
func revisions(u *unstructured.Unstructured, path ...string) string {
	if r := nestedString(u, append(slices.Clone(path), "revision")...); r != "" {
		return r
	}
	list, _, _ := unstructured.NestedStringSlice(u.Object, append(slices.Clone(path), "revisions")...)
	return strings.Join(list, ", ")
}

func lastDeployed(u *unstructured.Unstructured) string {
	history, _, _ := unstructured.NestedSlice(u.Object, "status", "history")
	if len(history) == 0 {
		return ""
	}
	h, _ := history[len(history)-1].(map[string]any)
	return str(h, "revision")
}

// artifactTime is when a source stored what it has now.
func artifactTime(u *unstructured.Unstructured) metav1.Time {
	return metav1.NewTime(at(nestedString(u, "status", "artifact", "lastUpdateTime")))
}

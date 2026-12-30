package gitops

import (
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// One app can hold a hundred resources, and its state is the worst of them. What
// matters is the managed workload itself, and when it was last changed:
//
//	workload_sync    Synced | OutOfSync | SyncFailed
//	workload_health  as Argo CD says, or Failed for a health check of Flux
//	deploys          the last changes, newest first: started, finished, revision
//	sync_error       why the last sync of Argo CD failed, whatever it failed on
//
// What the tool does not say about the workload stays out of the payload.

const maxDeploys = 10 // as many as Argo CD keeps

// deploy adds one change and returns it. The times stay text, as the tool wrote
// them. The revision is left out when it is not certain.
func deploy(p map[string]any, started, finished, revision string) map[string]any {
	list, _ := p["deploys"].([]any)
	if started == "" {
		started = finished
	}
	if started == "" || len(list) == maxDeploys {
		return nil
	}
	d := map[string]any{"started": started}
	if revision != "" {
		d["revision"] = revision
	}
	if finished != "" { // else it still runs
		d["finished"] = finished
	}
	p["deploys"] = append(list, d)
	return d
}

// entryOf finds an object in a list of Argo CD resources.
func entryOf(list []any, o *object) map[string]any {
	for _, x := range list {
		if e, _ := x.(map[string]any); o.is(str(e, "group"), str(e, "kind"), str(e, "namespace"), str(e, "name")) {
			return e
		}
	}
	return nil
}

func argocdState(app *unstructured.Unstructured, objects []*object, p map[string]any) {
	listed, _, _ := unstructured.NestedSlice(app.Object, "status", "resources")
	results, _, _ := unstructured.NestedSlice(app.Object, "status", "operationState", "syncResult", "resources")
	// On a retry, what the first try changed is reported as unchanged.
	retries, _, _ := unstructured.NestedInt64(app.Object, "status", "operationState", "retryCount")
	touched := false
	for _, o := range objects {
		result := entryOf(results, o)
		touched = touched || str(result, "status") == "Synced" &&
			(retries > 0 || !unchanged(str(result, "message")))
		if o.beside {
			continue
		}
		e := entryOf(listed, o)
		if sync := str(e, "status"); sync != "" && p["workload_sync"] != "OutOfSync" {
			p["workload_sync"] = sync
		}
		// Since Argo CD 3.0 the health per resource is left out by default
		// (controller.resource.health.persist).
		health, _ := e["health"].(map[string]any)
		if h := str(health, "status"); h != "" && (p["workload_health"] == nil || p["workload_health"] == "Healthy") {
			p["workload_health"] = h
		}
	}
	for _, o := range objects {
		if !o.beside && str(entryOf(results, o), "status") == "SyncFailed" {
			p["workload_sync"] = "SyncFailed"
		}
	}
	started := nestedString(app, "status", "operationState", "startedAt")
	dry, _, _ := unstructured.NestedBool(app.Object, "status", "operationState", "operation", "sync", "dryRun")
	if why := syncError(app, results, retries); why != "" && !dry {
		p["sync_error"] = truncate(why, 160)
	}
	if touched && !dry {
		deploy(p, started, nestedString(app, "status", "operationState", "finishedAt"),
			nestedString(app, "status", "operationState", "syncResult", "revision"))
	}
	history, _, _ := unstructured.NestedSlice(app.Object, "status", "history")
	for i := len(history) - 1; i >= 0; i-- { // the newest is the last
		h, _ := history[i].(map[string]any)
		// The operation above has its own entry, and says more. Only the last one can
		// be that: another sync can lie in the same second.
		if i == len(history)-1 && len(results) > 0 && !before(str(h, "deployedAt"), started) {
			continue
		}
		deploy(p, str(h, "deployStartedAt"), str(h, "deployedAt"), str(h, "revision"))
	}
}

// syncError says why the last sync failed, or nothing. With retries the operation
// stays Running for a long time. An app that is Synced has what is in Git, so an
// older failure does not matter any more.
func syncError(app *unstructured.Unstructured, results []any, retries int64) string {
	if nestedString(app, "status", "sync", "status") == "Synced" {
		return ""
	}
	for _, x := range results {
		if r, _ := x.(map[string]any); str(r, "status") == "SyncFailed" {
			return str(r, "kind") + "/" + str(r, "namespace") + "/" + str(r, "name") + " " + str(r, "message")
		}
	}
	phase := nestedString(app, "status", "operationState", "phase")
	if phase != "Failed" && phase != "Error" && (phase != "Running" || retries == 0) {
		return ""
	}
	if why := nestedString(app, "status", "operationState", "message"); why != "" {
		return why
	}
	return "phase " + phase
}

// unchanged reads the message of a sync. Client-side apply says "created",
// "configured" or "unchanged", with the warnings of the API server behind it.
// Server-side apply always says "serverside-applied" and replace "replaced", so a
// sync that is not unchanged only may have changed something.
func unchanged(message string) bool {
	first, _, _ := strings.Cut(message, ". ")
	return strings.HasSuffix(first, " unchanged")
}

func before(a, b string) bool {
	x, errX := time.Parse(time.RFC3339, a)
	y, errY := time.Parse(time.RFC3339, b)
	return errX == nil && (errY != nil || x.Before(y))
}

// fluxState reads the history. The time of the Ready condition is no use: Flux
// sets it to Unknown and back at every interval, also when nothing changed.
func fluxState(u *unstructured.Unstructured, objects []*object, p map[string]any) {
	history, _, _ := unstructured.NestedSlice(u.Object, "status", "history")
	if u.GetKind() == "HelmRelease" {
		for _, x := range history {
			h, _ := x.(map[string]any)
			deploy(p, str(h, "lastDeployed"), str(h, "lastDeployed"), str(h, "chartVersion"))
		}
	} else {
		for i, x := range history {
			h, _ := x.(map[string]any)
			// The same manifests have a second entry when their result changes,
			// such as a health check that fails later. That is no new deploy.
			if first := firstApplied(history, str(h, "digest")); first == i {
				at := str(h, "firstReconciled")
				started := at
				// Written at the end, after the health checks.
				if t, err := time.Parse(time.RFC3339, at); err == nil {
					if d, err := time.ParseDuration(str(h, "lastReconciledDuration")); err == nil {
						started = t.Add(-d).UTC().Format(time.RFC3339)
					}
				}
				meta, _ := h["metadata"].(map[string]any)
				rev, last := str(meta, "revision"), str(h, "lastReconciled")
				if at == last {
					deploy(p, started, at, rev)
					continue
				}
				// The entry stays when a newer commit has the same manifests, and
				// only its revision and this time move on. So the change came with
				// this commit or with an earlier one.
				if d := deploy(p, started, at, ""); d != nil && rev != "" && last != "" {
					d["latest_revision"], d["latest_at"] = rev, last
				}
			}
		}
	}

	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, x := range conds {
		c, _ := x.(map[string]any)
		if c["type"] != "Ready" || c["status"] != "False" || !namesOneOf(str(c, "message"), objects) {
			continue
		}
		if c["reason"] == "HealthCheckFailed" {
			p["workload_health"] = "Failed"
		} else {
			p["workload_sync"] = "SyncFailed"
		}
	}
}

func firstApplied(history []any, digest string) int {
	first, at := -1, ""
	for i, x := range history {
		h, _ := x.(map[string]any)
		if t := str(h, "firstReconciled"); str(h, "digest") == digest && (first < 0 || before(t, at)) {
			first, at = i, t
		}
	}
	return first
}

// namedRE is how Flux names a resource: Deployment/prod/api.
var namedRE = regexp.MustCompile(`([A-Za-z]+)/([a-z0-9-]+)/([a-z0-9][a-z0-9.-]*)`)

func namesOneOf(message string, objects []*object) bool {
	for _, m := range namedRE.FindAllStringSubmatch(message, -1) {
		for _, o := range objects {
			if !o.beside && strings.EqualFold(o.kind, m[1]) && o.namespace == m[2] && o.name == strings.TrimRight(m[3], ".-") {
				return true
			}
		}
	}
	return false
}

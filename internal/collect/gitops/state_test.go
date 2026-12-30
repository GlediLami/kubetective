package gitops

import (
	"fmt"
	"testing"
)

func TestStateOfTheWorkload(t *testing.T) {
	api := func(extra fields) fields {
		e := fields{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "api"}
		for k, v := range extra {
			e[k] = v
		}
		return e
	}
	objects := []*object{{group: "apps", kind: "deployment", namespace: "prod", name: "api"}, {kind: "configmap", namespace: "prod", name: "settings", beside: true}}
	argo := func(status fields) fields {
		p := fields{}
		argocdState(newObject("argoproj.io/v1alpha1", "Application", "argocd", "x", fields{"status": status}), objects, p)
		return p
	}
	fluxed := func(kind string, status fields) fields {
		p := fields{}
		fluxState(flux(kind, "flux-system", "x", nil, status), objects, p)
		return p
	}
	op := func(retries int64, results ...any) fields {
		return fields{"startedAt": "2026-08-07T14:00:00Z", "finishedAt": "2026-08-07T14:01:00Z", "retryCount": retries, "syncResult": fields{"revision": "new", "resources": results}}
	}
	history := []any{fields{"revision": "old", "deployedAt": "2026-08-06T10:00:00Z"}, fields{"revision": "new", "deployedAt": "2026-08-07T14:01:00Z"}}
	const newest, oldest = "map[finished:2026-08-07T14:01:00Z revision:new started:2026-08-07T14:00:00Z]", "map[finished:2026-08-06T10:00:00Z revision:old started:2026-08-06T10:00:00Z]"
	ready := func(reason, message string) []any {
		return []any{fields{"type": "Ready", "status": "False", "reason": reason, "message": message}}
	}
	for name, c := range map[string]struct {
		got  fields
		want string
	}{
		"state per resource":       {argo(fields{"resources": []any{api(fields{"status": "Synced", "health": fields{"status": "Healthy"}})}}), "map[workload_health:Healthy workload_sync:Synced]"},
		"health is not persisted":  {argo(fields{"resources": []any{api(fields{"status": "OutOfSync"})}}), "map[workload_sync:OutOfSync]"},
		"changed by the last sync": {argo(fields{"history": history, "operationState": op(0, api(fields{"status": "Synced", "message": "deployment.apps/api configured"}))}), "map[deploys:[" + newest + " " + oldest + "]]"},
		"not changed by it":        {argo(fields{"history": history, "operationState": op(0, api(fields{"status": "Synced", "message": "deployment.apps/api unchanged"}))}), "map[deploys:[" + oldest + "]]"},
		// The same commit was synced twice within a second, and the second sync found
		// nothing to do. The first one stays in the list, or the commit before it
		// would look like the last change.
		"synced twice in a second": {argo(fields{"history": []any{history[0], fields{"revision": "new", "deployStartedAt": "2026-08-07T14:00:00Z", "deployedAt": "2026-08-07T14:01:00Z"}, history[1]},
			"operationState": op(0, api(fields{"status": "Synced", "message": "deployment.apps/api unchanged"}))}), "map[deploys:[" + newest + " " + oldest + "]]"},
		"unchanged, with a warning": {argo(fields{"operationState": op(0, api(fields{"status": "Synced", "message": "deployment.apps/api unchanged. Warning: something is deprecated"}))}), "map[]"},
		"server-side apply":         {argo(fields{"operationState": op(0, api(fields{"status": "Synced", "message": "deployment.apps/api serverside-applied"}))}), "map[deploys:[" + newest + "]]"},
		"changed by the first try":  {argo(fields{"operationState": op(1, api(fields{"status": "Synced", "message": "deployment.apps/api unchanged"}))}), "map[deploys:[" + newest + "]]"},
		"its ConfigMap changed":     {argo(fields{"operationState": op(0, fields{"group": "", "kind": "ConfigMap", "namespace": "prod", "name": "settings", "status": "Synced", "message": "configmap/settings configured"})}), "map[deploys:[" + newest + "]]"},
		"sync failed":               {argo(fields{"resources": []any{api(fields{"status": "OutOfSync"})}, "operationState": op(0, api(fields{"status": "SyncFailed", "message": "denied"}))}), "map[sync_error:Deployment/prod/api denied workload_sync:SyncFailed]"},
		"retries for hours":         {argo(fields{"sync": fields{"status": "OutOfSync"}, "operationState": fields{"phase": "Running", "retryCount": int64(3), "message": "one or more objects failed to apply"}}), "map[sync_error:one or more objects failed to apply]"},
		"first try still runs":      {argo(fields{"sync": fields{"status": "OutOfSync"}, "operationState": fields{"phase": "Running", "message": "waiting for healthy state"}}), "map[]"},
		"failed, and synced since":  {argo(fields{"sync": fields{"status": "Synced"}, "operationState": fields{"phase": "Failed", "message": "hook failed"}}), "map[]"},
		"another resource failed":   {argo(fields{"sync": fields{"status": "OutOfSync"}, "operationState": op(0, fields{"kind": "Service", "namespace": "prod", "name": "x", "status": "SyncFailed", "message": "invalid port"})}), "map[sync_error:Service/prod/x invalid port]"},
		"a dry run failed":          {argo(fields{"sync": fields{"status": "OutOfSync"}, "operationState": fields{"phase": "Failed", "message": "denied", "operation": fields{"sync": fields{"dryRun": true}}}}), "map[]"},

		// The second entry of a digest is a new result, not a new deploy.
		"flux history": {fluxed("Kustomization", fields{"history": []any{
			fields{"digest": "b", "firstReconciled": "2026-08-07T14:20:00Z", "lastReconciledDuration": "5m0s", "metadata": fields{"revision": "new"}},
			fields{"digest": "b", "firstReconciled": "2026-08-07T14:01:00Z", "lastReconciled": "2026-08-07T14:01:00Z", "lastReconciledDuration": "1m0s", "metadata": fields{"revision": "new"}}}}), "map[deploys:[" + newest + "]]"},
		// A later commit with the same manifests takes over the entry.
		"flux moves the revision": {fluxed("Kustomization", fields{"history": []any{
			fields{"digest": "b", "firstReconciled": "2026-08-07T14:01:00Z", "lastReconciled": "2026-08-07T14:16:00Z", "lastReconciledDuration": "1m0s", "metadata": fields{"revision": "later"}}}}),
			"map[deploys:[map[finished:2026-08-07T14:01:00Z latest_at:2026-08-07T14:16:00Z latest_revision:later started:2026-08-07T14:00:00Z]]]"},
		"helm history":         {fluxed("HelmRelease", fields{"history": []any{fields{"chartVersion": "1.2.0", "lastDeployed": "2026-08-07T14:00:00Z"}}}), "map[deploys:[map[finished:2026-08-07T14:00:00Z revision:1.2.0 started:2026-08-07T14:00:00Z]]]"},
		"flux names it":        {fluxed("Kustomization", fields{"conditions": ready("HealthCheckFailed", "timeout waiting for: [Deployment/prod/api status: 'InProgress']")}), "map[workload_health:Failed]"},
		"flux names another":   {fluxed("Kustomization", fields{"conditions": ready("HealthCheckFailed", "timeout waiting for: [Deployment/prod/api-2 status: 'InProgress']")}), "map[]"},
		"flux cannot apply it": {fluxed("Kustomization", fields{"conditions": ready("ReconciliationFailed", "Deployment/prod/api dry-run failed: denied")}), "map[workload_sync:SyncFailed]"},
		"flux cannot build":    {fluxed("Kustomization", fields{"conditions": ready("BuildFailed", "kustomize build failed")}), "map[]"},
		"ready says no time":   {fluxed("Kustomization", fields{"conditions": []any{fields{"type": "Ready", "status": "True", "lastTransitionTime": "2026-08-07T14:00:00Z"}}}), "map[]"},
	} {
		if got := fmt.Sprint(c.got); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, c.want)
		}
	}
}

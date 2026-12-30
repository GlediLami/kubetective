package gitops

import (
	"context"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// The objects below have the conditions, reasons and messages that the
// controllers write:
//
//	https://github.com/fluxcd/kustomize-controller/blob/main/internal/controller/kustomization_controller.go
//	https://github.com/fluxcd/helm-controller/blob/main/internal/controller/helmrelease_controller.go
//	https://github.com/fluxcd/source-controller/blob/main/internal/controller/gitrepository_controller.go
//	https://github.com/fluxcd/source-controller/blob/main/internal/controller/helmchart_controller.go
//	https://github.com/argoproj/argo-cd/blob/master/controller/appcontroller.go
//	https://github.com/argoproj/argo-cd/blob/master/controller/sync.go
var testNow = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func parse(t *testing.T, text string) *unstructured.Unstructured {
	t.Helper()
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal([]byte(text), &u.Object); err != nil {
		t.Fatalf("%v in\n%s", err, text)
	}
	return u
}

const kustomizationHead = `
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: apps, namespace: flux-system, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {interval: 10m, path: ./apps, sourceRef: {kind: GitRepository, name: flux-system}}
`

const releaseHead = `
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: shop, namespace: prod, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {interval: 1h, chart: {spec: {chart: shop, version: 9.9.9, sourceRef: {kind: HelmRepository, name: charts}}}}
`

const appHead = `
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: shop, namespace: argocd, creationTimestamp: "2026-08-01T08:00:00Z"}
`

func TestInspect(t *testing.T) {
	automated := appHead + "spec: {destination: {namespace: prod}, syncPolicy: {automated: {selfHeal: true}}}\n"
	for name, c := range map[string]struct {
		text    string
		state   string
		reason  string
		message string // a part of it
		since   string
		overdue bool
	}{
		"kustomization is ready": {kustomizationHead + `
status:
  lastAppliedRevision: main@sha1:aaa
  lastAttemptedRevision: main@sha1:aaa
  conditions: [{type: Ready, status: "True", reason: ReconciliationSucceeded, message: "Applied revision: main@sha1:aaa", lastTransitionTime: "2026-10-01T11:55:00Z"}]
`, StateOK, "", "", "", false},
		// The Ready condition is one minute old, because Flux tried again then.
		"dry run fails for days": {kustomizationHead + `
status:
  lastAppliedRevision: main@sha1:aaa
  lastAttemptedRevision: main@sha1:bbb
  conditions:
  - {type: Ready, status: "False", reason: ReconciliationFailed, message: "Deployment/prod/api dry-run failed (Invalid): Deployment.apps \"api\" is invalid: spec.template.spec.containers[0].image: Required value", lastTransitionTime: "2026-10-01T11:59:00Z"}
  history:
  - {digest: "sha256:2", firstReconciled: "2026-09-28T09:00:00Z", lastReconciled: "2026-10-01T11:59:00Z", lastReconciledDuration: 1s, lastReconciledStatus: ReconciliationFailed, totalReconciliations: 500, metadata: {revision: main@sha1:bbb}}
  - {digest: "sha256:1", firstReconciled: "2026-08-01T08:01:00Z", lastReconciled: "2026-09-28T08:55:00Z", lastReconciledDuration: 1s, lastReconciledStatus: ReconciliationSucceeded, totalReconciliations: 900, metadata: {revision: main@sha1:aaa}}
`, StateFailed, "ReconciliationFailed", "Required value", "2026-09-28T09:00:00Z", true},
		"a health check that is tried again right now": {kustomizationHead + `
status:
  lastAppliedRevision: main@sha1:aaa
  lastAttemptedRevision: main@sha1:bbb
  conditions:
  - {type: Ready, status: Unknown, reason: Progressing, message: "Running health checks for revision main@sha1:bbb with a timeout of 5m0s", lastTransitionTime: "2026-10-01T11:59:00Z"}
  - {type: Reconciling, status: "True", reason: ProgressingWithRetry, message: "Running health checks", lastTransitionTime: "2026-10-01T11:59:00Z"}
  history:
  - {digest: "sha256:2", firstReconciled: "2026-10-01T09:05:00Z", lastReconciled: "2026-10-01T11:50:00Z", lastReconciledDuration: 5m, lastReconciledStatus: HealthCheckFailed, totalReconciliations: 15}
  - {digest: "sha256:1", firstReconciled: "2026-08-01T08:01:00Z", lastReconciled: "2026-10-01T09:00:00Z", lastReconciledDuration: 1s, lastReconciledStatus: ReconciliationSucceeded, totalReconciliations: 900}
`, StateFailed, "HealthCheckFailed", "", "2026-10-01T09:05:00Z", true},
		"a new revision rolls out": {kustomizationHead + `
status:
  lastAppliedRevision: main@sha1:aaa
  lastAttemptedRevision: main@sha1:bbb
  conditions: [{type: Ready, status: Unknown, reason: Progressing, message: "Reconciliation in progress", lastTransitionTime: "2026-10-01T11:40:00Z"}]
  history:
  - {digest: "sha256:1", firstReconciled: "2026-08-01T08:01:00Z", lastReconciled: "2026-10-01T11:30:00Z", lastReconciledDuration: 1s, lastReconciledStatus: ReconciliationSucceeded, totalReconciliations: 900}
`, StateOK, "", "", "", false},
		"failed a minute ago": {kustomizationHead + `
status:
  lastAppliedRevision: main@sha1:aaa
  conditions: [{type: Ready, status: "False", reason: BuildFailed, message: "kustomize build failed", lastTransitionTime: "2026-10-01T11:59:00Z"}]
  history: [{digest: "sha256:1", firstReconciled: "2026-08-01T08:01:00Z", lastReconciled: "2026-10-01T11:49:30Z", lastReconciledStatus: ReconciliationSucceeded}]
`, StateFailed, "BuildFailed", "kustomize build", "2026-10-01T11:59:00Z", true}, // no retry repairs a build error
		"a newer revision canceled the health check": {kustomizationHead + `
status:
  conditions: [{type: Ready, status: "False", reason: HealthCheckCanceled, message: "New reconciliation triggered by GitRepository/flux-system/flux-system", lastTransitionTime: "2026-10-01T10:00:00Z"}]
`, StateOK, "", "", "", false},
		"waits for another one": {kustomizationHead + `
status:
  conditions: [{type: Ready, status: "False", reason: DependencyNotReady, message: "dependency 'flux-system/infra' is not ready", lastTransitionTime: "2026-10-01T09:00:00Z"}]
`, StateWaiting, "DependencyNotReady", "infra", "2026-08-01T08:00:00Z", true},
		"suspended while broken": {strings.Replace(kustomizationHead, "spec: {", "spec: {suspend: true, ", 1) + `
status:
  conditions: [{type: Ready, status: "False", reason: BuildFailed, message: "kustomize build failed", lastTransitionTime: "2026-09-01T09:00:00Z"}]
`, StateSuspended, "", "", "", false},
		"no controller": {kustomizationHead, StateFailed, "NotSeen", "", "2026-08-01T08:00:00Z", true},
		"being deleted": {strings.Replace(kustomizationHead, "metadata: {", `metadata: {deletionTimestamp: "2026-10-01T09:00:00Z", `, 1) + `
status:
  conditions: [{type: Ready, status: "False", reason: BuildFailed, message: "kustomize build failed", lastTransitionTime: "2026-09-01T09:00:00Z"}]
`, StateOK, "", "", "", false},

		"release: retries are used up": {releaseHead + `
status:
  lastAttemptedRevision: 9.9.9
  conditions:
  - {type: Ready, status: "False", reason: RetriesExceeded, message: "Failed to upgrade after 1 attempt(s)", lastTransitionTime: "2026-10-01T11:58:00Z"}
  - {type: Stalled, status: "True", reason: RetriesExceeded, message: "Failed to upgrade after 1 attempt(s)", lastTransitionTime: "2026-09-29T10:05:00Z"}
  - {type: Released, status: "False", reason: UpgradeFailed, message: "Helm upgrade failed for release prod/shop with chart shop@9.9.9: cannot patch \"shop\" with kind Service: Service \"shop\" is invalid: spec.ports[0].port: Invalid value: 0", lastTransitionTime: "2026-09-29T10:00:00Z"}
  history: [{name: shop, namespace: prod, version: 2, status: failed, chartVersion: 9.9.9}, {name: shop, namespace: prod, version: 1, status: deployed, chartVersion: 9.9.8}]
`, StateFailed, "UpgradeFailed", "Invalid value", "2026-09-29T10:00:00Z", true},
		"release is ready": {releaseHead + `
status:
  conditions:
  - {type: Ready, status: "True", reason: UpgradeSucceeded, message: "Helm upgrade succeeded", lastTransitionTime: "2026-09-29T10:00:00Z"}
  - {type: Released, status: "True", reason: UpgradeSucceeded, message: "Helm upgrade succeeded", lastTransitionTime: "2026-09-29T10:00:00Z"}
`, StateOK, "", "", "", false},

		"app: sync failed": {automated + `
status:
  sync: {status: OutOfSync, revision: bbb}
  health: {status: Healthy}
  conditions: [{type: SyncError, message: "Failed last sync attempt to [bbb]: one or more objects failed to apply, reason: x", lastTransitionTime: "2026-09-30T10:01:00Z"}]
  operationState: {phase: Failed, message: "one or more objects failed to apply, reason: Service \"shop\" is invalid: spec.ports: Required value", startedAt: "2026-09-30T10:00:00Z", finishedAt: "2026-09-30T10:00:30Z", syncResult: {revision: bbb}}
`, StateFailed, "SyncError", "Required value", "2026-09-30T10:00:30Z", true},
		"app: manual sync failed": {appHead + `
status:
  sync: {status: OutOfSync, revision: bbb}
  operationState: {phase: Failed, message: "one or more synchronization tasks are not valid", startedAt: "2026-09-30T10:00:00Z", finishedAt: "2026-09-30T10:00:30Z", syncResult: {revision: bbb}}
`, StateFailed, "SyncFailed", "not valid", "2026-09-30T10:00:30Z", true},
		"app: a later revision went in": {appHead + `
status:
  sync: {status: Synced, revision: ccc}
  health: {status: Healthy}
  operationState: {phase: Failed, message: "one or more objects failed to apply", finishedAt: "2026-09-30T10:00:30Z", syncResult: {revision: bbb}}
`, StateOK, "", "", "", false},
		"app: a dry run failed": {appHead + `
status:
  sync: {status: Synced, revision: aaa}
  operationState: {phase: Failed, message: "one or more objects failed to apply (dry run)", finishedAt: "2026-09-30T10:00:30Z", operation: {sync: {dryRun: true}}, syncResult: {revision: aaa}}
`, StateOK, "", "", "", false},
		"app: comparison error": {appHead + `
status:
  sync: {status: Unknown}
  conditions: [{type: ComparisonError, message: "Failed to load target state: failed to generate manifest for source 1 of 1: rpc error: code = Unknown desc = authentication required", lastTransitionTime: "2026-09-30T10:00:00Z"}]
`, StateFailed, "ComparisonError", "authentication required", "2026-09-30T10:00:00Z", true},
		"app: only a warning": {appHead + `
status:
  sync: {status: Synced}
  health: {status: Healthy}
  conditions: [{type: OrphanedResourceWarning, message: "Application has 3 orphaned resources", lastTransitionTime: "2026-09-01T10:00:00Z"}]
`, StateOK, "", "", "", false},
		"app: waits for a healthy resource": {automated + `
status:
  sync: {status: OutOfSync, revision: bbb}
  operationState: {phase: Running, message: "waiting for healthy state of apps/Deployment/api", startedAt: "2026-10-01T10:00:00Z"}
`, StateFailed, "SyncWaiting", "apps/Deployment/api", "2026-10-01T10:00:00Z", true},
		"app: waits for five minutes": {automated + `
status:
  sync: {status: OutOfSync, revision: bbb}
  operationState: {phase: Running, message: "waiting for healthy state of apps/Deployment/api", startedAt: "2026-10-01T11:55:00Z"}
`, StateProgressing, "", "waiting for healthy state", "", false}, // no failure, and no proof of health
		"app: automated sync does not start": {automated + `
status:
  sync: {status: OutOfSync, revision: bbb}
  health: {status: Healthy}
  resources: [{group: apps, kind: Deployment, namespace: prod, name: shop, status: OutOfSync}]
  operationState: {phase: Succeeded, finishedAt: "2026-09-30T10:00:30Z", syncResult: {revision: aaa}}
`, StateOutOfSync, "OutOfSync", "", "", false}, // a sync window does this
		"app: out of sync, nobody asked for automated sync": {appHead + `
status:
  sync: {status: OutOfSync, revision: bbb}
  health: {status: Healthy}
  operationState: {phase: Succeeded, finishedAt: "2026-09-30T10:00:30Z", syncResult: {revision: aaa}}
`, StateDrifted, "OutOfSync", "", "", false},
		"app: automated sync is switched off": {appHead + `
spec: {syncPolicy: {automated: {enabled: false}}}
status:
  sync: {status: OutOfSync, revision: bbb}
  operationState: {phase: Succeeded, finishedAt: "2026-09-30T10:00:30Z", syncResult: {revision: aaa}}
`, StateDrifted, "OutOfSync", "", "", false},
		"app: paused after a rollback": {automated + `
status:
  sync: {status: OutOfSync, revision: bbb}
  conditions: [{type: AutoSyncPausedWarning, message: "Skipping auto-sync: revision bbb was rolled back", lastTransitionTime: "2026-09-30T10:00:00Z"}]
  operationState: {phase: Succeeded, finishedAt: "2026-09-30T10:00:30Z", syncResult: {revision: aaa}}
`, StateDrifted, "OutOfSync", "", "", false},
		"app: only has to delete something": {automated + `
status:
  sync: {status: OutOfSync, revision: bbb}
  resources: [{kind: Service, namespace: prod, name: shop, status: Synced}, {kind: ConfigMap, namespace: prod, name: old, status: OutOfSync, requiresPruning: true}]
  operationState: {phase: Succeeded, finishedAt: "2026-09-30T10:00:30Z", syncResult: {revision: aaa}}
`, StateDrifted, "OutOfSync", "", "", false},
		"app: degraded": {automated + `
status:
  sync: {status: Synced, revision: aaa}
  health: {status: Degraded}
`, StateDegraded, "Degraded", "", "", false},

		// A source that fails keeps its last artifact.
		"git login refused": {`
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: flux-system, namespace: flux-system}
spec: {interval: 1m, url: "https://git.example.com/x.git"}
status:
  artifact: {revision: main@sha1:aaa, lastUpdateTime: "2026-09-20T10:00:00Z"}
  conditions:
  - {type: FetchFailed, status: "True", reason: AuthenticationFailed, message: "failed to checkout and determine revision: unable to clone 'https://git.example.com/x.git': authentication required", lastTransitionTime: "2026-09-28T10:00:00Z"}
  - {type: Ready, status: "False", reason: AuthenticationFailed, message: "failed to checkout and determine revision: unable to clone 'https://git.example.com/x.git': authentication required", lastTransitionTime: "2026-10-01T11:59:00Z"}
  - {type: ArtifactInStorage, status: "True", reason: Succeeded, message: "stored artifact for revision 'main@sha1:aaa'", lastTransitionTime: "2026-09-20T10:00:00Z"}
`, StateFailed, "AuthenticationFailed", "authentication required", "2026-09-28T10:00:00Z", true},
		"helm repository without a status, as for OCI": {`
apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: charts, namespace: prod}
spec: {type: oci, url: "oci://registry.example.com/charts"}
`, StateOK, "", "", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			u := inspect(parse(t, c.text), testNow)
			if u.State != c.state || u.Broken() && u.Reason != c.reason || !strings.Contains(u.Message, c.message) {
				t.Errorf("state %q, reason %q, message %q", u.State, u.Reason, u.Message)
			}
			since := ""
			if u.Broken() && !u.Since.IsZero() {
				since = u.Since.UTC().Format(time.RFC3339)
			}
			if since != c.since || u.Overdue(testNow) != c.overdue {
				t.Errorf("since %q (want %q), overdue %v", since, c.since, u.Overdue(testNow))
			}
		})
	}
}

func TestDependencyInTheSameNamespace(t *testing.T) {
	u := inspect(parse(t, releaseHead+`
status:
  conditions: [{type: Ready, status: "False", reason: DependencyNotReady, message: "dependency 'prod/db' is not ready", lastTransitionTime: "2026-10-01T09:00:00Z"}]
`), testNow)
	if u.WaitsFor.String() != "helmrelease/prod/db" {
		t.Errorf("waits for %s", u.WaitsFor)
	}
}

// updateClient serves all kinds of Flux and Argo CD.
func updateClient(objs ...*unstructured.Unstructured) *fake.FakeDynamicClient {
	kinds := map[schema.GroupVersionResource]string{{Version: "v1", Resource: "events"}: "EventList"}
	for kind, gr := range updateResources {
		gvr, _ := allServed(gr)
		kinds[gvr] = map[string]string{"kustomization": "Kustomization", "helmrelease": "HelmRelease", "application": "Application", "gitrepository": "GitRepository",
			"ocirepository": "OCIRepository", "helmrepository": "HelmRepository", "helmchart": "HelmChart", "bucket": "Bucket"}[kind] + "List"
	}
	var list []runtime.Object
	for _, o := range objs {
		list = append(list, o)
	}
	return fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, list...)
}

func allServed(gr schema.GroupResource) (schema.GroupVersionResource, bool) {
	return (&Collector{}).serves(gr)
}

const okStatus = `
status:
  lastAppliedRevision: main@sha1:aaa
  conditions: [{type: Ready, status: "True", reason: ReconciliationSucceeded, lastTransitionTime: "2026-09-20T09:00:00Z"}]
`

func brokenGit() string {
	return `
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: flux-system, namespace: flux-system}
status:
  artifact: {revision: main@sha1:aaa, lastUpdateTime: "2026-09-20T10:00:00Z"}
  conditions: [{type: FetchFailed, status: "True", reason: GitOperationFailed, message: "failed to checkout and determine revision: couldn't find remote ref \"refs/heads/main\"", lastTransitionTime: "2026-09-28T10:00:00Z"}]
`
}

const chartFails = `
apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmChart
metadata: {name: prod-shop, namespace: prod}
spec: {chart: shop, version: 9.9.9, sourceRef: {kind: HelmRepository, name: charts}}
status:
  artifact: {revision: 9.9.8}
  conditions:
  - {type: BuildFailed, status: "True", reason: InvalidChartReference, message: "invalid chart reference: failed to get chart version for remote reference: no 'shop' chart with version matching '9.9.9' found", lastTransitionTime: "2026-09-29T10:00:00Z"}
  - {type: Ready, status: "False", reason: InvalidChartReference, message: "invalid chart reference: failed to get chart version for remote reference: no 'shop' chart with version matching '9.9.9' found", lastTransitionTime: "2026-09-29T10:00:00Z"}
`

func failingRefs(us *Updates) string {
	var out []string
	for _, f := range us.Failing {
		s := f.Ref.String()
		for _, a := range f.Affects {
			s += " <" + a.String()
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func TestList(t *testing.T) {
	infra := strings.Replace(kustomizationHead, "name: apps", "name: infra", 1)
	waits := kustomizationHead + `
status:
  conditions: [{type: Ready, status: "False", reason: DependencyNotReady, message: "dependency 'flux-system/infra' is not ready", lastTransitionTime: "2026-10-01T09:00:00Z"}]
`
	buildFails := `
status:
  conditions: [{type: Ready, status: "False", reason: BuildFailed, message: "kustomize build failed: x", lastTransitionTime: "2026-10-01T09:00:00Z"}]
`
	noArtifact := `
status:
  conditions: [{type: Ready, status: "False", reason: ArtifactFailed, message: "Source artifact not found, retrying in 30s", lastTransitionTime: "2026-10-01T09:00:00Z"}]
`
	releaseOK := releaseHead + `
status:
  helmChart: prod/prod-shop
  conditions: [{type: Ready, status: "True", reason: UpgradeSucceeded, lastTransitionTime: "2026-09-20T09:00:00Z"}]
`
	for name, c := range map[string]struct {
		objs                            []string
		failing, suspended, unused, not string
	}{
		"nothing fails":                    {objs: []string{kustomizationHead + okStatus}},
		"a source with ready users":        {objs: []string{brokenGit(), kustomizationHead + okStatus}, failing: "gitrepository/flux-system/flux-system <kustomization/flux-system/apps"},
		"a source is the reason":           {objs: []string{brokenGit(), kustomizationHead + noArtifact}, failing: "gitrepository/flux-system/flux-system <kustomization/flux-system/apps"},
		"its own fault next to the source": {objs: []string{brokenGit(), kustomizationHead + buildFails}, failing: "gitrepository/flux-system/flux-system <kustomization/flux-system/apps; kustomization/flux-system/apps"},
		"nobody uses the source":           {objs: []string{brokenGit()}, unused: "gitrepository/flux-system/flux-system"},
		"only a suspended one uses it": {objs: []string{brokenGit(), strings.Replace(kustomizationHead, "spec: {", "spec: {suspend: true, ", 1) + okStatus},
			unused: "gitrepository/flux-system/flux-system", suspended: "kustomization/flux-system/apps"},
		"the one that waits comes last":        {objs: []string{waits, infra + buildFails}, failing: "kustomization/flux-system/infra; kustomization/flux-system/apps"},
		"a chart fails behind a ready release": {objs: []string{chartFails, releaseOK}, failing: "helmrelease/prod/shop"},
	} {
		t.Run(name, func(t *testing.T) {
			var objs []*unstructured.Unstructured
			for _, o := range c.objs {
				objs = append(objs, parse(t, o))
			}
			us, err := List(context.Background(), updateClient(objs...), allServed, "", testNow)
			if err != nil {
				t.Fatal(err)
			}
			if got := failingRefs(us); got != c.failing {
				t.Errorf("failing: %s\nwant:    %s", got, c.failing)
			}
			if got := join(us.Suspended); got != c.suspended {
				t.Errorf("suspended: %s", got)
			}
			if got := join(us.Unused); got != c.unused {
				t.Errorf("unused: %s", got)
			}
		})
	}
}

func join(refs []model.ResourceRef) string {
	var out []string
	for _, r := range refs {
		out = append(out, r.String())
	}
	return strings.Join(out, " ")
}

func TestListOfOneNamespace(t *testing.T) {
	fails := `
status:
  inventory: {entries: [{id: prod_api_apps_Deployment, v: v1}]}
  conditions: [{type: Ready, status: "False", reason: BuildFailed, message: "kustomize build failed: x", lastTransitionTime: "2026-10-01T09:00:00Z"}]
`
	other := strings.Replace(kustomizationHead, "name: apps", "name: other", 1) + strings.Replace(fails, "prod_api", "dev_api", 1)
	app := appHead + `
spec: {destination: {server: "https://kubernetes.default.svc", namespace: dev}}
status:
  conditions: [{type: ComparisonError, message: "x", lastTransitionTime: "2026-09-30T10:00:00Z"}]
`
	dyn := updateClient(parse(t, kustomizationHead+fails), parse(t, other), parse(t, app))
	us, err := List(context.Background(), dyn, allServed, "prod", testNow)
	if err != nil || failingRefs(us) != "kustomization/flux-system/apps" {
		t.Errorf("failing %s, %v", failingRefs(us), err)
	}
}

func TestListNamesWhatItMayNotRead(t *testing.T) {
	dyn := updateClient(parse(t, kustomizationHead+okStatus))
	dyn.PrependReactor("list", "applications", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", nil)
	})
	us, err := List(context.Background(), dyn, allServed, "", testNow)
	if err != nil || strings.Join(us.Missed, " ") != "applications.argoproj.io" {
		t.Errorf("missed %v, %v", us.Missed, err)
	}
}

func TestManages(t *testing.T) {
	k := inspect(parse(t, kustomizationHead+`
status: {inventory: {entries: [{id: prod_api_apps_Deployment, v: v1}]}}
`), testNow)
	h := inspect(parse(t, releaseHead), testNow)
	us := &Updates{flux: []*unstructured.Unstructured{k.obj, h.obj}}
	api := Workload{ResourceRef: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}}
	if !us.Managers(api)[k.Ref] || us.Managers(api)[h.Ref] {
		t.Error("api belongs to the kustomization and to no release")
	}
	api.Name = "api-2"
	if us.Managers(api)[k.Ref] {
		t.Error("api-2 only has a similar name")
	}
	api.Annotations = map[string]string{"meta.helm.sh/release-name": "shop", "meta.helm.sh/release-namespace": "prod"}
	if !us.Managers(api)[h.Ref] {
		t.Error("the annotations name the release")
	}
}

func investigated(t *testing.T, dyn *fake.FakeDynamicClient, kind, ns, name string) []model.Observation {
	t.Helper()
	obs, _, err := New(dyn).Collect(context.Background(), &collect.ScopePlan{Targets: []model.ResourceRef{{Kind: kind, Namespace: ns, Name: name}}, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

func TestCollectAnUpdate(t *testing.T) {
	obs := investigated(t, updateClient(parse(t, brokenGit()), parse(t, kustomizationHead+okStatus)), "ks", "flux-system", "apps")
	target, failed, ok := analyze.UpdateFacts(obs)
	if !ok || target.Resource.Kind != "kustomization" || failed.Resource.Kind != "gitrepository" {
		t.Errorf("target %v, failed %v, %v", target.Resource, failed.Resource, ok)
	}
	if f := analyze.FailedUpdate(failed); f.Class != analyze.UpdateNotFound {
		t.Errorf("class %s", f.Class)
	}
}

func TestMessageOfTheLastTryComesFromTheEvent(t *testing.T) {
	event := `
apiVersion: v1
kind: Event
metadata: {name: apps.1, namespace: flux-system}
type: Warning
reason: HealthCheckFailed
lastTimestamp: "2026-10-01T11:50:00Z"
involvedObject: {kind: Kustomization, name: apps, namespace: flux-system}
message: "health check failed after 5m0s: timeout waiting for: [Deployment/prod/api status: 'InProgress']"
`
	k := kustomizationHead + `
status:
  conditions: [{type: Ready, status: Unknown, reason: Progressing, message: "Reconciliation in progress", lastTransitionTime: "2026-10-01T11:59:00Z"}]
  history: [{digest: "sha256:2", firstReconciled: "2026-10-01T09:05:00Z", lastReconciled: "2026-10-01T11:50:00Z", lastReconciledStatus: HealthCheckFailed}]
`
	_, failed, ok := analyze.UpdateFacts(investigated(t, updateClient(parse(t, k), parse(t, event)), "kustomization", "flux-system", "apps"))
	if f := analyze.FailedUpdate(failed); !ok || f.Class != analyze.UpdateHealth || f.Object.String() != "deployment/prod/api" {
		t.Errorf("fault %+v, %v", f, ok)
	}
	// After many tries Kubernetes puts a prefix before the message.
	many := strings.Replace(event, `message: "`, `message: "(combined from similar events): `, 1)
	_, failed, _ = analyze.UpdateFacts(investigated(t, updateClient(parse(t, k), parse(t, many)), "kustomization", "flux-system", "apps"))
	if m, _ := failed.Payload["message"].(string); !strings.HasPrefix(m, "health check failed") {
		t.Errorf("message %q", m)
	}
}

func TestUpdateThatIsNotThere(t *testing.T) {
	obs := investigated(t, updateClient(parse(t, appHead)), "application", "prod", "shop")
	if len(obs) != 1 || obs[0].Kind != "target.missing" || strings.Join(analyze.PayloadStrings(obs[0].Payload, "similar"), " ") != "application/argocd/shop" {
		t.Errorf("got %+v", obs)
	}
	dyn := updateClient()
	dyn.PrependReactor("get", "applications", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", nil)
	})
	var kinds []string
	for _, o := range investigated(t, dyn, "application", "prod", "shop") {
		kinds = append(kinds, o.Kind)
	}
	if got := strings.Join(kinds, " "); got != "target.unread read.failed" {
		t.Errorf("got %s", got)
	}
}

// A source can have users that this scan did not read.
func TestUsersOfABrokenSource(t *testing.T) {
	uses := strings.Replace(kustomizationHead, "spec: {", "spec: {targetNamespace: prod, ", 1) + okStatus
	here := strings.Replace(brokenGit(), "namespace: flux-system", "namespace: prod", 1)
	for name, c := range map[string]struct {
		objs                    []string
		ns                      string
		refuse                  bool
		failing, unused, unsure string
	}{
		"used elsewhere":          {objs: []string{brokenGit(), kustomizationHead + okStatus}, ns: "dev"},
		"used by this namespace":  {objs: []string{brokenGit(), uses}, ns: "prod", failing: "gitrepository/flux-system/flux-system <kustomization/flux-system/apps"},
		"it is in this namespace": {objs: []string{here}, ns: "prod", unsure: "gitrepository/prod/flux-system"},
		"everything was read":     {objs: []string{brokenGit()}, unused: "gitrepository/flux-system/flux-system"},
		"releases were refused":   {objs: []string{brokenGit()}, refuse: true, unsure: "gitrepository/flux-system/flux-system"},
	} {
		t.Run(name, func(t *testing.T) {
			var objs []*unstructured.Unstructured
			for _, o := range c.objs {
				objs = append(objs, parse(t, o))
			}
			dyn := updateClient(objs...)
			if c.refuse {
				dyn.PrependReactor("list", "helmreleases", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "helmreleases"}, "", nil)
				})
			}
			us, err := List(context.Background(), dyn, allServed, c.ns, testNow)
			if err != nil {
				t.Fatal(err)
			}
			if failingRefs(us) != c.failing || join(us.Unused) != c.unused || join(us.Unsure) != c.unsure {
				t.Errorf("failing %q, unused %q, unsure %q", failingRefs(us), join(us.Unused), join(us.Unsure))
			}
		})
	}
}

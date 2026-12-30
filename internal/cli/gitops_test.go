package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	gitopscollect "github.com/GlediLami/kubetective/internal/collect/gitops"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func crashing(name string) workload {
	w := healthy(name)
	w.age = 10 * time.Minute
	w.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", RestartCount: 4, State: waiting("CrashLoopBackOff", ""),
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(time.Minute)}}}
	return w
}

func stamp(d time.Duration) string { return ago(d).UTC().Format(time.RFC3339) }

// argoApp was synced 12 minutes ago, 2 minutes before the pods of crashing().
func argoApp(name, health, ns, workload string) *unstructured.Unstructured {
	return customObj("argoproj.io/v1alpha1", "Application", "argocd", name, map[string]any{
		"spec": map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": ns}},
		"status": map[string]any{"health": map[string]any{"status": health}, "sync": map[string]any{"status": "Synced"},
			"history":   []any{map[string]any{"revision": "9f2c1a7d", "deployStartedAt": stamp(12 * time.Minute), "deployedAt": stamp(11 * time.Minute)}},
			"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": ns, "name": workload, "status": "Synced"}}}})
}

func gitopsDiagnose(t *testing.T, refused bool, kind, name string, objs ...runtime.Object) *api.InvestigationResult {
	t.Helper()
	return gitopsDiagnoseWorkload(t, crashing("a"), refused, kind, name, objs...)
}

func gitopsDiagnoseWorkload(t *testing.T, w workload, refused bool, kind, name string, objs ...runtime.Object) *api.InvestigationResult {
	t.Helper()
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}:             "ApplicationList",
		{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}: "KustomizationList",
		{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}:        "HelmReleaseList",
	}, objs...)
	if refused {
		dyn.PrependReactor("list", "applications", func(a k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", nil)
		})
	}
	res, err := newEngine(k8scollect.New(cluster(nil, w)), gitopscollect.New(dyn)).Investigate(context.Background(), &api.InvestigationRequest{
		Target: model.ResourceRef{Kind: kind, Namespace: "prod", Name: name}, Window: api.Since(30 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func blamedGitOps(res *api.InvestigationResult) (names []string) {
	for _, h := range res.Hypotheses {
		if h.Category == model.CatConfig {
			names = append(names, strings.TrimPrefix(h.ID, "configregression."))
		}
	}
	return names
}

func TestAppOfAnotherTeamIsNotBlamed(t *testing.T) {
	res := gitopsDiagnose(t, false, "deployment", "a",
		argoApp("payments", "Degraded", "payments", "payments"), argoApp("alpha", "Degraded", "prod", "alpha"), argoApp("a", "Degraded", "dev", "a"))
	if got := blamedGitOps(res); len(got) != 0 {
		t.Errorf("blamed %v", got)
	}
	for _, o := range res.Observations {
		if strings.HasPrefix(o.Kind, "gitops.") {
			t.Errorf("collected %+v", o)
		}
	}
	wantTop(t, res, model.CatCrashLoop, "")
}

func TestAppThatManagesTheWorkloadIsBlamed(t *testing.T) {
	kustomization := customObj("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", map[string]any{"status": map[string]any{
		"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": "HealthCheckFailed", "message": "health check failed"}},
		"history":    []any{map[string]any{"digest": "sha256:1", "firstReconciled": stamp(7 * time.Minute), "lastReconciledDuration": "5m0s", "metadata": map[string]any{"revision": "main@sha1:9f2c1a7d"}}}}})
	labelled := customObj("apps/v1", "Deployment", "prod", "a", nil)
	labelled.SetLabels(map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"})
	for name, c := range map[string]struct {
		objs []runtime.Object
		want string
	}{
		"argo cd":             {[]runtime.Object{argoApp("team-shop", "Degraded", "prod", "a"), argoApp("payments", "Degraded", "payments", "payments")}, "team-shop"},
		"flux in flux-system": {[]runtime.Object{labelled, kustomization}, "apps"},
	} {
		for _, target := range [][2]string{{"deployment", "a"}, {"pod", "a-abc12-x1"}, {"namespace", "prod"}} {
			t.Run(name+"/"+target[0], func(t *testing.T) {
				res := gitopsDiagnose(t, false, target[0], target[1], c.objs...)
				if got := blamedGitOps(res); len(got) != 1 || got[0] != c.want {
					t.Fatalf("blamed %v, want %s", got, c.want)
				}
				wantTop(t, res, model.CatConfig, "a change preceded the incident")
				traced := false
				for _, e := range res.Evidence {
					traced = traced || e.ID == "configregression."+c.want+".change" && len(e.Facts) > 0
				}
				if !traced {
					t.Error("the change on the workload is not linked to the app")
				}
			})
		}
	}
}

// A workload that crashes makes its own app Degraded. Only a change of the
// workload shortly before the failure makes the app a cause.
func TestTroubleOfAnAppIsNoChange(t *testing.T) {
	const day = 24 * time.Hour
	set := func(v any, path ...string) func(*unstructured.Unstructured) {
		return func(u *unstructured.Unstructured) { _ = unstructured.SetNestedField(u.Object, v, path...) }
	}
	synced := func(started, finished time.Duration) func(*unstructured.Unstructured) {
		return set([]any{map[string]any{"revision": "9f2c1a7d", "deployStartedAt": stamp(started), "deployedAt": stamp(finished)}}, "status", "history")
	}
	resource := func(sync, health string) func(*unstructured.Unstructured) {
		return set([]any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "a", "status": sync, "health": map[string]any{"status": health}},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "b", "status": "OutOfSync", "health": map[string]any{"status": "Degraded"}}}, "status", "resources")
	}
	operation := func(status, message string) func(*unstructured.Unstructured) {
		return set(map[string]any{"startedAt": stamp(12 * time.Minute), "finishedAt": stamp(11 * time.Minute), "syncResult": map[string]any{"revision": "9f2c1a7d", "resources": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "a", "status": status, "message": message}}}}, "status", "operationState")
	}
	oos := set("OutOfSync", "status", "sync", "status")
	old := crashing("a")
	old.age = 3 * day
	old.status.ContainerStatuses[0].State = running(false, time.Minute)
	old.status.ContainerStatuses[0].LastTerminationState.Terminated.FinishedAt = ago(2 * time.Minute)
	type change = func(*unstructured.Unstructured)
	for name, c := range map[string]struct {
		w       workload
		changes []change
		claim   string // of the regression, or nothing
		top     bool
	}{
		"its own crash":             {crashing("a"), []change{synced(3*day, 3*day), resource("Synced", "Degraded")}, "", false},
		"another resource":          {crashing("a"), []change{synced(3*day, 3*day), oos, resource("Synced", "Healthy")}, "", false},
		"no state per resource":     {crashing("a"), []change{synced(3*day, 3*day), oos}, "", false},
		"synced after the failure":  {crashing("a"), []change{synced(5*time.Minute, 4*time.Minute)}, "", false},
		"synced long before":        {crashing("a"), []change{synced(2*time.Hour, 2*time.Hour)}, "", false},
		"pod older than the sync":   {old, []change{synced(12*time.Minute, 11*time.Minute)}, "", false},
		"sync changed other things": {crashing("a"), []change{operation("Synced", "deployment.apps/a unchanged")}, "", false},
		"synced shortly before":     {crashing("a"), []change{operation("Synced", "deployment.apps/a configured")}, "a change preceded the incident. Argo CD application shop deployed revision 9f2c1a7d 2 minutes before the failure", true},
		// The cause is not known then. It is a hint below the crash loop.
		"differs from git": {crashing("a"), []change{synced(3*day, 3*day), oos, resource("OutOfSync", "Degraded")}, "a differs from Git, says Argo CD application shop", false},
		"not applied":      {crashing("a"), []change{operation("SyncFailed", "admission webhook denied the request")}, "Argo CD application shop could not apply a", false},
	} {
		t.Run(name, func(t *testing.T) {
			app := argoApp("shop", "Degraded", "prod", "a")
			for _, change := range c.changes {
				change(app)
			}
			res := gitopsDiagnoseWorkload(t, c.w, false, "deployment", "a", app)
			claim := ""
			for _, h := range res.Hypotheses {
				if h.Category == model.CatConfig {
					claim = h.Claim
				}
			}
			if (claim == "") != (c.claim == "") || !strings.Contains(claim, c.claim) {
				t.Errorf("claim %q, want %q", claim, c.claim)
			}
			if top := topHypothesis(res); top == nil || (top.Category == model.CatConfig) != c.top {
				t.Errorf("top = %+v", top)
			}
		})
	}
}

// Its app is in trouble because of something else: a Service has no pods.
func TestAppOfAServiceIsNotBlamed(t *testing.T) {
	app := argoApp("network", "Degraded", "prod", "x")
	list, _, _ := unstructured.NestedSlice(app.Object, "status", "resources")
	_ = unstructured.SetNestedSlice(app.Object, append(list, map[string]any{"group": "", "kind": "Service", "namespace": "prod", "name": "a"}), "status", "resources")
	if got := blamedGitOps(gitopsDiagnose(t, false, "deployment", "a", app)); len(got) != 0 {
		t.Errorf("blamed %v", got)
	}
}

func TestRefusedGitOpsIsAGap(t *testing.T) {
	res := gitopsDiagnose(t, true, "deployment", "a")
	var out bytes.Buffer
	if err := renderText(&out, res, nil); err != nil {
		t.Fatal(err)
	}
	const want = "may not read Argo CD applications, so a GitOps change behind this could be missed"
	if n := strings.Count(out.String(), want); n != 1 || strings.Contains(out.String(), "collector gitops failed") {
		t.Errorf("gap shown %d times:\n%s", n, out.String())
	}
}

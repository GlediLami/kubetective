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

func argoApp(name, health, ns, workload string) *unstructured.Unstructured {
	return customObj("argoproj.io/v1alpha1", "Application", "argocd", name, map[string]any{
		"spec": map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": ns}},
		"status": map[string]any{"health": map[string]any{"status": health}, "sync": map[string]any{"status": "OutOfSync"},
			"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": ns, "name": workload}}}})
}

func gitopsDiagnose(t *testing.T, refused bool, kind, name string, objs ...runtime.Object) *api.InvestigationResult {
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
	res, err := newEngine(k8scollect.New(cluster(nil, crashing("a"))), gitopscollect.New(dyn)).Investigate(context.Background(), &api.InvestigationRequest{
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
		"conditions": []any{map[string]any{"type": "Ready", "status": "False", "message": "health check failed"}}}})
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

// Its app is in trouble because of something else: a ConfigMap has no health.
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
	t.Log(out.String())
}

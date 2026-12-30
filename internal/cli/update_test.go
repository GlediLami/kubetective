package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	gitopscollect "github.com/GlediLami/kubetective/internal/collect/gitops"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

var gitopsLists = map[schema.GroupVersionResource]string{
	{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}:             "ApplicationList",
	{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}: "KustomizationList",
	{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}:        "HelmReleaseList",
	{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "gitrepositories"}:   "GitRepositoryList",
	{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "helmcharts"}:        "HelmChartList",
	{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "helmrepositories"}:  "HelmRepositoryList",
	{Version: "v1", Resource: "events"}:                                               "EventList",
}

func fluxCondition(typ, status, reason, message string) any {
	return map[string]any{"type": typ, "status": status, "reason": reason, "message": message, "lastTransitionTime": ago(5 * time.Minute).UTC().Format("2006-01-02T15:04:05Z")}
}

// fluxApps is the Kustomization flux-system/apps with the given conditions.
func fluxApps(conditions ...any) *unstructured.Unstructured {
	u := customObj("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", map[string]any{
		"spec":   map[string]any{"interval": "10m", "sourceRef": map[string]any{"kind": "GitRepository", "name": "flux-system"}},
		"status": map[string]any{"lastAppliedRevision": "main@sha1:aaa", "conditions": conditions}})
	u.SetCreationTimestamp(metav1.NewTime(ago(240 * time.Hour).Time))
	return u
}

func investigateUpdate(t *testing.T, target model.ResourceRef, objs ...runtime.Object) *api.InvestigationResult {
	t.Helper()
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), gitopsLists, objs...)
	res, err := newEngine(k8scollect.New(fake.NewClientset()), gitopscollect.New(dyn)).Investigate(context.Background(), &api.InvestigationRequest{Target: target})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestInvestigateAnUpdate(t *testing.T) {
	apps := model.ResourceRef{Kind: "ks", Namespace: "flux-system", Name: "apps"}
	for name, c := range map[string]struct {
		condition           any
		side                model.Side
		claim, action, more string
	}{
		"field not valid": {fluxCondition("Ready", "False", "ReconciliationFailed", `Deployment/prod/api dry-run failed (Invalid): Deployment.apps "api" is invalid: spec.replicas: Invalid value: -1`),
			model.SideWorkload, "refuses deployment/prod/api", "fix spec.replicas of deployment/prod/api. The API server does not accept -1. Change it in Git, or revert the last change there", ""},
		"webhook": {fluxCondition("Ready", "False", "ReconciliationFailed", `Deployment/prod/api dry-run failed: admission webhook "validate.kyverno.svc-fail" denied the request: no`),
			model.SideSetup, "validate.kyverno.svc-fail", "ask the owner of the rule. Change it in Git", ""},
		"webhook that is down": {fluxCondition("Ready", "False", "ReconciliationFailed", `Deployment/prod/api dry-run failed: failed calling webhook "validate.kyverno.svc-fail": no endpoints available for service "kyverno"`),
			model.SideSetup, "The webhook validate.kyverno.svc-fail does not answer", "find the pods behind the webhook", ""},
		"health": {fluxCondition("Ready", "False", "HealthCheckFailed", `health check failed after 5m0s: timeout waiting for: [Deployment/prod/api status: 'InProgress']`),
			model.SideUnclear, "deployment/prod/api does not get healthy", "kubetective investigate deployment/api -n prod", ""},
		"unknown message": {fluxCondition("Ready", "False", "ReconciliationFailed", `something new`),
			model.SideUnclear, "could not apply the update: something new", "read the message of the controller", ""},
		"dependency": {fluxCondition("Ready", "False", "DependencyNotReady", `dependency 'flux-system/infra' is not ready`),
			model.SideUnclear, "waits for kustomization/flux-system/infra", "kubetective investigate kustomization/infra -n flux-system", ""},
	} {
		t.Run(name, func(t *testing.T) {
			res := investigateUpdate(t, apps, fluxApps(c.condition))
			if len(res.Hypotheses) != 1 || !strings.Contains(res.Hypotheses[0].Claim, c.claim) || res.Incident.Status != "UPDATEFAILED" {
				t.Fatalf("status %s, hypotheses %+v", res.Incident.Status, res.Hypotheses)
			}
			if res.Who == nil || res.Who.Side != c.side {
				t.Errorf("who = %+v", res.Who)
			}
			if len(res.Recommendations) != 1 || !strings.Contains(res.Recommendations[0].Action, c.action) {
				t.Errorf("recommendations = %+v", res.Recommendations)
			}
			if res.Check != "kubectl get kustomizations.kustomize.toolkit.fluxcd.io apps -n flux-system" {
				t.Errorf("check = %q", res.Check)
			}
			for _, e := range res.Evidence {
				if len(e.Facts) == 0 {
					t.Errorf("%s has no fact", e.ID)
				}
			}
		})
	}
}

func TestAdviceForAFailedUpdateNamesTheRevision(t *testing.T) {
	apps := model.ResourceRef{Kind: "kustomization", Namespace: "flux-system", Name: "apps"}
	k := fluxApps(fluxCondition("Ready", "False", "BuildFailed", "kustomize build failed: no such file"))
	_ = unstructured.SetNestedField(k.Object, "main@sha1:9f2c1a7d00000000000000000000000000000000", "status", "lastAttemptedRevision")
	if a := advice(t, investigateUpdate(t, apps, k)); !strings.HasSuffix(a, ". Change it in Git, or revert revision main@sha1:9f2c1a7d there") {
		t.Error(a)
	}
	// A login has nothing to revert.
	k = fluxApps(fluxCondition("Ready", "False", "DecryptionFailed", "sops: no key"))
	if a := advice(t, investigateUpdate(t, apps, k)); strings.Contains(a, "revert") {
		t.Error(a)
	}
}

func TestInvestigateAReadyUpdate(t *testing.T) {
	apps := model.ResourceRef{Kind: "kustomization", Namespace: "flux-system", Name: "apps"}
	res := investigateUpdate(t, apps, fluxApps(fluxCondition("Ready", "True", "ReconciliationSucceeded", "Applied revision: main@sha1:aaa")))
	if len(res.Hypotheses) > 0 || res.Who != nil || res.Incident.Status == model.StatusUnknown {
		t.Errorf("status %s, %+v", res.Incident.Status, res.Hypotheses)
	}
	res = investigateUpdate(t, apps)
	if res.Incident.Status != model.StatusNoData || len(res.EvidenceGaps) == 0 || res.EvidenceGaps[0].Category != model.GapNotFound {
		t.Errorf("missing object: %s, %+v", res.Incident.Status, res.EvidenceGaps)
	}
}

func TestScanConditions(t *testing.T) {
	c, err := scanConditions(config.ScanSettings{Grace: "15m", Conditions: map[string]string{"Synced": "ignore"}})
	if err != nil || c.Grace != 15*time.Minute || c.Bad["Synced"] != "ignore" {
		t.Errorf("got %+v, %v", c, err)
	}
	for _, s := range []config.ScanSettings{{Grace: "ten"}, {Grace: "-1m"}, {Conditions: map[string]string{"Ready": "bad"}}, {IgnoreKinds: []string{"["}}} {
		if _, err := scanConditions(s); err == nil {
			t.Errorf("%+v is accepted", s)
		}
	}
}

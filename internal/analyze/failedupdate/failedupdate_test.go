package failedupdate

import (
	"context"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

func update(ref, state, reason, message string) model.Observation {
	p := strings.Split(ref, "/")
	return model.Observation{ID: ref, Kind: "gitops.update", Resource: model.ResourceRef{Kind: p[0], Namespace: p[1], Name: p[2]},
		Payload: map[string]any{"state": state, "reason": reason, "message": message, "app_namespace": "prod"}}
}

// The messages are those of the controllers, of Helm, of the API server and of
// kustomize. The formats are in the sources named in
// internal/collect/gitops/update_test.go and in
//
//	https://github.com/fluxcd/pkg/blob/main/ssa/manager_wait.go
//	https://github.com/fluxcd/source-controller/blob/main/internal/helm/repository/chart_repository.go
//	https://github.com/argoproj/argo-cd/blob/master/util/argo/argo.go
//	https://github.com/argoproj/argo-cd/blob/master/gitops-engine/pkg/sync/sync_context.go
func TestWhyItFailed(t *testing.T) {
	const k, h, a, g = "kustomization/flux-system/apps", "helmrelease/prod/shop", "application/argocd/shop", "gitrepository/flux-system/flux-system"
	for _, c := range []struct {
		ref, reason, message string
		class                analyze.UpdateClass
		object               string
	}{
		{h, "ChartFailed", "invalid chart reference: failed to get chart version for remote reference: no 'shop' chart with version matching '9.9.9' found", analyze.UpdateNotFound, ""},
		{h, "SourceNotReady", "HelmChart 'prod/prod-shop' is not ready: does not have an artifact", analyze.UpdateNoSource, ""},
		{h, "ValuesError", "could not resolve Secret chart values reference 'prod/shop-values' with key 'values.yaml': secrets \"shop-values\" not found", analyze.UpdateValues, ""},
		{h, "UpgradeFailed", "Helm upgrade failed for release prod/shop with chart shop@1.2.3: values don't meet the specifications of the schema(s) in the following chart(s):\nshop:\n- replicas: Invalid type. Expected: integer, given: string", analyze.UpdateValues, ""},
		{h, "UpgradeFailed", "Helm upgrade failed for release prod/shop with chart shop@1.2.3: context deadline exceeded", analyze.UpdateTimeout, ""},
		{h, "InstallFailed", "Helm install failed for release prod/shop with chart shop@1.2.3: unable to build kubernetes objects from release manifest: resource mapping not found for name: \"shop\" namespace: \"\" from \"\": no matches for kind \"ServiceMonitor\" in version \"monitoring.coreos.com/v1\"\nensure CRDs are installed first", analyze.UpdateNoKind, ""},
		{h, "UpgradeFailed", "Helm upgrade failed for release prod/shop with chart shop@1.2.3: template: shop/templates/deployment.yaml:404:3: executing \"x\" at <.Values.a.b>: nil pointer evaluating interface {}.b", analyze.UpdateBuild, ""},
		{h, "UpgradeFailed", "Helm upgrade failed for release prod/shop with chart shop@1.2.3: cannot patch \"db\" with kind StatefulSet: StatefulSet.apps \"db\" is invalid: spec: Forbidden: updates to statefulset spec for fields other than 'replicas' are forbidden", analyze.UpdateImmutable, ""},
		{h, "UpgradeFailed", "Helm upgrade failed for release prod/shop with chart shop@1.2.3: another operation (install/upgrade/rollback) is in progress", analyze.UpdateLocked, ""},
		{h, "TestFailed", "Helm test failed for release prod/shop with chart shop@1.2.3: 1 error occurred:\n\t* pod shop-test failed", analyze.UpdateTest, ""},

		{k, "ReconciliationFailed", "Deployment/prod/api dry-run failed (Invalid): Deployment.apps \"api\" is invalid: spec.template.spec.containers[0].image: Required value", analyze.UpdateInvalid, "deployment/prod/api"},
		{k, "ReconciliationFailed", "Deployment/prod/api dry-run failed (Forbidden): deployments.apps \"api\" is forbidden: User \"system:serviceaccount:prod:deployer\" cannot patch resource \"deployments\" in API group \"apps\" in the namespace \"prod\"", analyze.UpdateForbidden, "deployment/prod/api"},
		{k, "ReconciliationFailed", "Pod/prod/tool dry-run failed (Forbidden): pods \"tool\" is forbidden: violates PodSecurity \"restricted:latest\": allowPrivilegeEscalation != false", analyze.UpdatePolicy, "pod/prod/tool"},
		{k, "ReconciliationFailed", "Deployment/prod/api dry-run failed: admission webhook \"validate.kyverno.svc-fail\" denied the request: resource Deployment/prod/api was blocked due to the following policies", analyze.UpdatePolicy, "deployment/prod/api"},
		{k, "ReconciliationFailed", "Deployment/prod/api dry-run failed (InternalError): Internal error occurred: failed calling webhook \"validate.kyverno.svc-fail\": failed to call webhook: Post \"https://kyverno-svc.kyverno.svc:443/validate/fail?timeout=10s\": dial tcp 10.0.0.1:443: connect: connection refused", analyze.UpdateWebhookDown, "deployment/prod/api"},
		{k, "ReconciliationFailed", "Database/prod/db dry-run failed: no matches for kind \"Database\" in version \"db.example.com/v1\"", analyze.UpdateNoKind, "database/prod/db"},
		{k, "BuildFailed", "kustomization path not found: stat /tmp/kustomization-123/apps/prod: no such file or directory", analyze.UpdateNotFound, ""},
		{k, "BuildFailed", "kustomize build failed: accumulating resources: accumulation err='accumulating resources from 'x.yaml': open /tmp/x.yaml: no such file or directory'", analyze.UpdateBuild, ""},
		{k, "BuildFailed", "failed to decrypt and format 'secrets.yaml': error decrypting sops tree: no matching key", analyze.UpdateDecrypt, ""},
		{k, "AccessDenied", "can't access 'GitRepository/other/x', cross-namespace references have been blocked", analyze.UpdateForbidden, ""},
		{k, "HealthCheckFailed", "health check failed after 5m0s: timeout waiting for: [Deployment/prod/api status: 'InProgress']", analyze.UpdateHealth, "deployment/prod/api"},
		{k, "ReconciliationFailed", "something nobody has seen before", analyze.UpdateOther, ""},

		{g, "AuthenticationFailed", "failed to checkout and determine revision: unable to clone 'https://git.example.com/x.git': authentication required", analyze.UpdateLogin, ""},
		{g, "GitOperationFailed", "failed to checkout and determine revision: unable to clone 'ssh://git@git.example.com/x': dial tcp: lookup git.example.com on 10.96.0.10:53: no such host", analyze.UpdateUnreachable, ""},
		{g, "GitOperationFailed", "failed to checkout and determine revision: couldn't find remote ref \"refs/heads/prod\"", analyze.UpdateNotFound, ""},

		{a, "ComparisonError", "Failed to load target state: failed to generate manifest for source 1 of 1: rpc error: code = Unknown desc = authentication required", analyze.UpdateLogin, ""},
		{a, "ComparisonError", "Failed to load target state: failed to generate manifest for source 1 of 1: rpc error: code = Unknown desc = apps/shop: app path does not exist", analyze.UpdateNotFound, ""},
		{a, "ComparisonError", "Failed to load target state: failed to generate manifest for source 1 of 1: rpc error: code = Unknown desc = Manifest generation error (cached): `helm template . --name-template shop` failed exit status 1: Error: execution error at (shop/templates/a.yaml:1:4): image is required", analyze.UpdateBuild, ""},
		{a, "InvalidSpecError", "application destination server 'https://kubernetes.default.svc' and namespace 'prod' do not match any of the allowed destinations in project 'team'", analyze.UpdateProject, ""},
		{a, "SyncFailed", "one or more objects failed to apply, reason: resource apps:Deployment is not permitted in project team", analyze.UpdateProject, ""},
		{a, "SyncWaiting", "waiting for healthy state of apps/Deployment/api and 2 more resources", analyze.UpdateHealth, "deployment/prod/api"},
		{a, "SyncWaiting", "waiting for healthy state of /Service/web", analyze.UpdateHealth, "service/prod/web"},
	} {
		o := update(c.ref, "failed", c.reason, c.message)
		f := analyze.FailedUpdate(o)
		object := ""
		if f.Object.Name != "" {
			object = f.Object.String()
		}
		if f.Class != c.class || object != c.object && c.object != "" {
			t.Errorf("%s\n got %s %s, want %s %s", c.message, f.Class, object, c.class, c.object)
		}
		if claim := Claim(o); strings.Contains(claim, "://") || strings.Contains(claim, "\n") || strings.Contains(claim, "10.0.0.1") {
			t.Errorf("claim = %s", claim)
		}
	}
}

func analyzed(t *testing.T, obs ...model.Observation) ([]model.Hypothesis, []model.Finding) {
	t.Helper()
	findings, hypotheses, _, err := New().Analyze(context.Background(), &analyze.AnalysisInput{Observations: obs})
	if err != nil {
		t.Fatal(err)
	}
	return hypotheses, findings
}

func TestFineUpdatesHaveNoCause(t *testing.T) {
	for _, state := range []string{"ok", "suspended", "degraded", "drifted", "out-of-sync"} {
		if h, f := analyzed(t, update("application/argocd/shop", state, "", "")); len(h)+len(f) > 0 {
			t.Errorf("%s: %+v", state, h)
		}
	}
	if h, _ := analyzed(t, model.Observation{Kind: "pod.state"}); len(h) > 0 {
		t.Errorf("got %+v", h)
	}
}

func TestWaitingIsNoFaultOfItsOwn(t *testing.T) {
	o := update("kustomization/flux-system/apps", "waiting", "DependencyNotReady", "dependency 'flux-system/infra' is not ready")
	o.Payload["waits_for"] = "kustomization/flux-system/infra"
	h, f := analyzed(t, o)
	if len(h) != 1 || h[0].Category != model.CatUpdateWaiting || f[0].Severity != model.SevWarning || !strings.Contains(h[0].Claim, "kustomization/flux-system/infra") {
		t.Errorf("got %+v", h)
	}
}

func TestSourceIsBlamedOnlyForWhatItCauses(t *testing.T) {
	source := update("gitrepository/flux-system/flux-system", "failed", "GitOperationFailed", "couldn't find remote ref \"refs/heads/prod\"")
	source.Payload["context"] = true
	k := func(state, reason, message string) model.Observation {
		o := update("kustomization/flux-system/apps", state, reason, message)
		o.Payload["source_object"] = "gitrepository/flux-system/flux-system"
		return o
	}
	h, _ := analyzed(t, k("ok", "", ""), source)
	if len(h) != 1 || !strings.Contains(h[0].Claim, "remote ref") {
		t.Errorf("an update that gets nothing new: %+v", h)
	}
	h, _ = analyzed(t, k("failed", "BuildFailed", "kustomize build failed: x"), source)
	if len(h) != 1 || !strings.Contains(h[0].Claim, "kustomize build failed") {
		t.Errorf("an update with a fault of its own: %+v", h)
	}
	other := k("ok", "", "")
	other.Payload["source_object"] = "gitrepository/flux-system/other"
	if h, _ = analyzed(t, other, source); len(h) > 0 {
		t.Errorf("a source that it does not use: %+v", h)
	}
}

package cli

import (
	"bytes"
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	gitopscollect "github.com/GlediLami/kubetective/internal/collect/gitops"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/scan"
)

// scanAll scans a cluster with Flux, Argo CD, cert-manager and two operators, with
// the real engine.
func scanAll(t *testing.T, typed []runtime.Object, custom ...*unstructured.Unstructured) *scan.Result {
	t.Helper()
	lists := maps.Clone(gitopsLists)
	add := func(group, version, resource, kind string) {
		lists[schema.GroupVersionResource{Group: group, Version: version, Resource: resource}] = kind + "List"
	}
	add("messaging.acme.example", "v1", "brokers", "Broker")
	add("s3.acme.example", "v1", "buckets", "Bucket")
	add("gateway.networking.k8s.io", "v1", "gateways", "Gateway")
	add("gateway.networking.k8s.io", "v1", "httproutes", "HTTPRoute")
	add("cert-manager.io", "v1", "certificates", "Certificate")
	add("cert-manager.io", "v1", "certificaterequests", "CertificateRequest")
	add("cert-manager.io", "v1", "clusterissuers", "ClusterIssuer")
	add("apiextensions.k8s.io", "v1", "customresourcedefinitions", "CustomResourceDefinition")
	client := answerLogs(fake.NewSimpleClientset(typed...))
	for gvr, k := range lists {
		if gvr.Group == "" || gvr.Group == "apiextensions.k8s.io" || gvr.Group == "gateway.networking.k8s.io" {
			continue
		}
		client.Resources = append(client.Resources, &metav1.APIResourceList{GroupVersion: gvr.GroupVersion().String(), APIResources: []metav1.APIResource{{Name: gvr.Resource, Kind: strings.TrimSuffix(k, "List"), Namespaced: true, Verbs: []string{"get", "list"}}, {Name: gvr.Resource + "/status", Kind: "x", Namespaced: true}}})
	}
	var objs []runtime.Object
	for _, u := range custom {
		if made := u.GetCreationTimestamp(); made.IsZero() {
			u.SetCreationTimestamp(ago(240 * time.Hour))
		}
		objs = append(objs, u)
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objs...)
	res, err := scan.Run(context.Background(), client, newEngine(k8scollect.New(client).WithDynamic(dyn), gitopscollect.New(dyn)), scan.Options{Dynamic: dyn, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func rfc(d time.Duration) string { return ago(d).UTC().Format(time.RFC3339) }

// The incidents 02, 06, 08, 10, 12 and 16 of the blind test of v1.7 with the real
// engine, see hack/live/blind/third. Each of them needs its cause and a next step.
func TestScanAfterTheBlindTest(t *testing.T) {
	const sync = "one or more synchronization tasks completed unsuccessfully (retried 2 times)."
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "billing-schema", Namespace: "billing", CreationTimestamp: ago(3 * time.Minute)},
		Status: batchv1.JobStatus{Failed: 2, Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "Job has reached the specified backoff limit", LastTransitionTime: ago(time.Minute)}}}}
	app := customObj("argoproj.io/v1alpha1", "Application", "argocd", "billing", map[string]any{
		"spec": map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "billing"}, "syncPolicy": map[string]any{"automated": map[string]any{"prune": true}}},
		"status": map[string]any{"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "OutOfSync", "revision": "7c1e0b94"},
			"conditions": []any{map[string]any{"type": "SyncError", "message": "Failed last sync attempt to 7c1e0b94: " + sync, "lastTransitionTime": rfc(time.Minute)}},
			"operationState": map[string]any{"phase": "Failed", "message": sync, "startedAt": rfc(3 * time.Minute), "finishedAt": rfc(time.Minute), "retryCount": int64(2),
				"syncResult": map[string]any{"revision": "7c1e0b94", "resources": []any{map[string]any{"group": "batch", "version": "v1", "kind": "Job", "namespace": "billing", "name": "billing-schema", "hookType": "PreSync", "hookPhase": "Failed", "message": "Job has reached the specified backoff limit"}}}}}})
	release := customObj("helm.toolkit.fluxcd.io/v2", "HelmRelease", "storefront", "storefront", map[string]any{
		"spec": map[string]any{"interval": "30m", "chart": map[string]any{"spec": map[string]any{"chart": "podinfo", "version": "6.16.0", "sourceRef": map[string]any{"kind": "HelmRepository", "name": "charts"}}}},
		"status": map[string]any{"history": []any{map[string]any{"name": "storefront", "version": int64(3), "status": "deployed", "chartVersion": "6.16.0"}}, "conditions": []any{condAgo("Ready", "False", "RollbackSucceeded", "Helm rollback to previous release storefront/storefront.v1 with chart podinfo@6.16.0 succeeded", time.Minute),
			condAgo("Released", "False", "UpgradeFailed", "Helm upgrade failed for release storefront/storefront with chart podinfo@6.16.0: context deadline exceeded", 2*time.Minute),
			condAgo("Remediated", "True", "RollbackSucceeded", "Helm rollback to previous release storefront/storefront.v1 with chart podinfo@6.16.0 succeeded", time.Minute)}}})
	loyalty := ks("loyalty", "", condAgo("Ready", "False", "ReconciliationFailed", `Deployment/loyalty/podinfo dry-run failed (Invalid): Deployment.apps "podinfo" is invalid: spec.selector: Invalid value: {"matchLabels":{"app":"podinfo","team":"loyalty"}}: field is immutable`, 2*time.Minute))
	starts := ks("shop", "", condAgo("Ready", "False", "HealthCheckFailed", "health check failed after 2m0s: timeout waiting for: [Deployment/shop/web status: 'InProgress']", 90*time.Second))
	broker := customObj("messaging.acme.example/v1", "Broker", "events", "events", map[string]any{"status": map[string]any{"phase": "Failed", "message": "upgrade from 3.11 to 3.13 is not supported, upgrade to 3.12 first", "currentVersion": "3.11"}})
	audit := customObj("messaging.acme.example/v1", "Broker", "events", "audit", map[string]any{"status": map[string]any{"phase": "Running", "lastError": "connection reset by peer while reading node stats"}})
	bucket := customObj("s3.acme.example/v1", "Bucket", "exports", "exports", map[string]any{"status": map[string]any{"conditions": []any{
		condAgo("Synced", "False", "ReconcileError", "create failed: AccessDenied: user platform-provisioner is not authorized to perform s3:CreateBucket", 15*time.Minute), condAgo("Ready", "False", "Creating", "", 15*time.Minute)}}})
	cert := customObj("cert-manager.io/v1", "Certificate", "mail-gw", "mail-gw", map[string]any{
		"spec":   map[string]any{"secretName": "mail-gw-tls", "issuerRef": map[string]any{"kind": "ClusterIssuer", "name": "internal"}},
		"status": map[string]any{"notBefore": rfc(16 * time.Minute), "notAfter": rfc(-44 * time.Minute), "renewalTime": rfc(14 * time.Minute), "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}})
	res := scanAll(t, []runtime.Object{job}, app, release, loyalty, starts, broker, audit, bucket, cert)
	var text bytes.Buffer
	res.Text(&text)
	t.Logf("\n%s", &text)
	for _, want := range []string{
		"job/billing/billing-schema", "it is the PreSync hook of application/argocd/billing, so that update failed",
		"helmrelease/storefront/storefront", "Helm upgrade failed for release storefront/storefront",
		"The update changes a field of deployment/loyalty/podinfo that cannot change",
		"broker/events/events is not ready (Failed): upgrade from 3.11 to 3.13 is not supported",
		"give platform-provisioner the right s3:CreateBucket",
		"Its issuer clusterissuer/internal does not exist.", "next: create clusterissuer/internal again",
		"too early to say, scan again in some minutes: 1", "kustomization/flux-system/shop\n    began to fail 1 minute ago",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("no %q", want)
		}
	}
	if len(res.Items) != 5 || strings.Contains(text.String(), "audit") || strings.Contains(text.String(), "nothing is broken") {
		t.Errorf("%d items", len(res.Items))
	}
	for _, it := range res.Items {
		if it.Next == "" {
			t.Errorf("%s has no next step", it.Target)
		}
	}
}

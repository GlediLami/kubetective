package cli

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	gitopscollect "github.com/GlediLami/kubetective/internal/collect/gitops"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/scan"
)

func condAgo(typ, status, reason, msg string, d time.Duration) any {
	m := fluxCondition(typ, status, reason, msg).(map[string]any)
	m["lastTransitionTime"] = ago(d).UTC().Format("2006-01-02T15:04:05Z")
	return m
}

func ks(name string, inv string, c any) *unstructured.Unstructured {
	u := fluxApps(c)
	u.SetName(name)
	if inv != "" {
		_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{"id": inv, "v": "v1"}}, "status", "inventory", "entries")
	}
	return u
}

// The whole way with the real engine: three operators, one broken workload and
// everything that hangs on it. The scenarios flux-* are recorded from here.
func TestScanWithFluxAndOperators(t *testing.T) {
	lists := maps.Clone(gitopsLists)
	es := schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}
	lists[es] = "ExternalSecretList"
	for r, k := range map[string]string{"gateways": "GatewayList", "httproutes": "HTTPRouteList"} {
		lists[schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: r}] = k
	}
	lists[schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}] = "CertificateList"
	lists[schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}] = "CustomResourceDefinitionList"

	hr := customObj("helm.toolkit.fluxcd.io/v2", "HelmRelease", "shop", "redis", map[string]any{
		"spec":   map[string]any{"interval": "10m", "chart": map[string]any{"spec": map[string]any{"chart": "redis", "version": "99.1.0", "sourceRef": map[string]any{"kind": "HelmRepository", "name": "bitnami"}}}},
		"status": map[string]any{"helmChart": "shop/shop-redis", "conditions": []any{condAgo("Ready", "False", "SourceNotReady", "HelmChart 'shop/shop-redis' is not ready: invalid chart reference: failed to get chart version for remote reference: no 'redis' chart with version matching '99.1.0' found", 74*time.Hour)}}})
	chart := customObj("source.toolkit.fluxcd.io/v1", "HelmChart", "shop", "shop-redis", map[string]any{
		"spec":   map[string]any{"chart": "redis", "version": "99.1.0", "sourceRef": map[string]any{"kind": "HelmRepository", "name": "bitnami"}},
		"status": map[string]any{"conditions": []any{condAgo("Ready", "False", "InvalidChartReference", "invalid chart reference: failed to get chart version for remote reference: no 'redis' chart with version matching '99.1.0' found", 74*time.Hour)}}})
	for _, u := range []*unstructured.Unstructured{hr, chart} {
		u.SetCreationTimestamp(metav1.NewTime(ago(240 * time.Hour).Time))
	}
	health := ks("web", "prod_web_apps_Deployment", condAgo("Ready", "False", "HealthCheckFailed", "health check failed after 5m0s: timeout waiting for: [Deployment/prod/web status: 'InProgress']", 26*time.Hour))
	webhook := ks("apps", "prod_api_apps_Deployment", condAgo("Ready", "False", "ReconciliationFailed", `Deployment/prod/api dry-run failed: admission webhook "validate.kyverno.svc-fail" denied the request: resource Deployment/prod/api was blocked due to the following policies: require-owner-label`, 50*time.Hour))
	infra := ks("infra", "", condAgo("Ready", "False", "BuildFailed", "kustomize build failed: accumulating resources: accumulation err='accumulating resources from 'crds.yaml': open /tmp/kustomization-1/crds.yaml: no such file or directory'", 50*time.Hour))
	waits := ks("tenants", "", condAgo("Ready", "False", "DependencyNotReady", "dependency 'flux-system/infra' is not ready", 49*time.Hour))
	_ = unstructured.SetNestedSlice(waits.Object, []any{map[string]any{"name": "infra"}}, "spec", "dependsOn")
	objs := []runtime.Object{hr, chart, health, webhook, infra, waits}
	for i := range 12 {
		e := customObj("external-secrets.io/v1", "ExternalSecret", "shop", fmt.Sprintf("shop-%02d", i), map[string]any{"status": map[string]any{"conditions": []any{
			condAgo("Ready", "False", "SecretSyncedError", "could not get secret data from provider: AccessDeniedException", time.Duration(30*60+i)*time.Minute)}}})
		objs = append(objs, e)
	}
	yes := true
	lab := map[string]string{"app": "web", "kustomize.toolkit.fluxcd.io/name": "web", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"}
	one := int32(1)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod", UID: "d", Labels: lab, CreationTimestamp: ago(900 * time.Hour)}, Spec: appsv1.DeploymentSpec{Replicas: &one, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}, Status: appsv1.DeploymentStatus{Replicas: 1}}
	plab := maps.Clone(lab)
	plab["pod-template-hash"] = "5d"
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-5d", Namespace: "prod", UID: "r", Labels: plab, CreationTimestamp: ago(26 * time.Hour), OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "d", Controller: &yes}}}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-5d-x1", Namespace: "prod", UID: "p", Labels: plab, CreationTimestamp: ago(26 * time.Hour), OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-5d", UID: "r", Controller: &yes}}},
		Spec:   corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "web", Image: "registry.example.com/web:2.4"}}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "web", Image: "registry.example.com/web:2.4", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "Back-off pulling image"}}}}}}
	ev := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e1", Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "web-5d-x1", UID: "p"}, Type: "Warning", Reason: "Failed", Message: `Failed to pull image "registry.example.com/web:2.4": rpc error: code = NotFound desc = failed to pull and unpack image: not found`, LastTimestamp: ago(3 * time.Minute), FirstTimestamp: ago(26 * time.Hour), Count: 300}
	client := fake.NewClientset(dep, rs, pod, ev)
	for gvr, k := range lists {
		if gvr.Group == "" || gvr.Group == "apiextensions.k8s.io" || gvr.Group == "gateway.networking.k8s.io" || gvr.Group == "cert-manager.io" || gvr.Group == "argoproj.io" {
			continue
		}
		client.Resources = append(client.Resources, &metav1.APIResourceList{GroupVersion: gvr.GroupVersion().String(), APIResources: []metav1.APIResource{{Name: gvr.Resource, Kind: k[:len(k)-4], Namespaced: true, Verbs: []string{"get", "list"}}, {Name: gvr.Resource + "/status", Kind: "x", Namespaced: true}}})
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objs...)
	eng := newEngine(k8scollect.New(client).WithDynamic(dyn), gitopscollect.New(dyn))
	res, err := scan.Run(context.Background(), client, eng, scan.Options{Dynamic: dyn, Since: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	var text bytes.Buffer
	res.Text(&text)
	for _, want := range []string{
		"6 problem(s): 1 broken workload(s), 4 failed update(s), 1 kind(s) of custom resources that are not ready",
		"also failing because of it: kustomization/flux-system/web",
		"12 externalsecrets.external-secrets.io are not ready (SecretSyncedError)",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("the scan does not say %q:\n%s", want, &text)
		}
	}
	sides := map[string]model.Side{"apps": model.SideSetup, "infra": model.SideWorkload, "redis": model.SideWorkload, "tenants": model.SideUnclear, "shop-11": model.SideUnclear}
	for _, it := range res.Items {
		if want, ok := sides[it.Target.Name]; ok && (it.Who == nil || it.Who.Side != want) {
			t.Errorf("%s: who = %+v, want %s", it.Target, it.Who, want)
		}
	}
	if last := res.Items[len(res.Items)-1].Target.Name; last != "tenants" {
		t.Errorf("the update that only waits comes last, not %s", last)
	}
}

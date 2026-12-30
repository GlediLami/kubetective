package cli

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	gitopscollect "github.com/GlediLami/kubetective/internal/collect/gitops"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

// everything is one cluster with a problem of each type: a pod that crashes, an
// update with a field that is not valid, custom resources that are not ready, a
// webhook that cannot answer, and a certificate that is not renewed.
func everything(t *testing.T) (*fake.Clientset, *dynfake.FakeDynamicClient, api.Investigator) {
	t.Helper()
	lists := maps.Clone(gitopsLists)
	served := map[schema.GroupVersionResource]string{
		{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}:         "CertificateList",
		{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}:  "ExternalSecretList",
		{Group: "policies.example.com", Version: "v1", Resource: "policyservers"}:   "PolicyServerList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:   "GatewayList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}: "HTTPRouteList",
	}
	maps.Copy(lists, served)
	lists[schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}] = "CustomResourceDefinitionList"

	update := ks("apps", "prod_b_apps_Deployment", condAgo("Ready", "False", "ReconciliationFailed", `Deployment/prod/b dry-run failed (Invalid): Deployment.apps "b" is invalid: spec.replicas: Invalid value: -1`, 5*time.Hour))
	secret := customObj("external-secrets.io/v1", "ExternalSecret", "shop", "db", map[string]any{"status": map[string]any{"conditions": []any{condAgo("Ready", "False", "SecretSyncedError", "AccessDeniedException", 30*time.Hour)}}})
	server := customObj("policies.example.com/v1", "PolicyServer", "policy", "main", map[string]any{"status": map[string]any{"conditions": []any{condAgo("Ready", "False", "NoLicense", "the license ended", 3*time.Hour)}}})
	cert := certificateWith(20*24*time.Hour+time.Hour, -10*24*time.Hour-time.Hour)
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, update, secret, server, cert)

	yes := true
	hook := policyHook("check.policy.example.com")
	hook.Webhooks[0].NamespaceSelector = nil
	c := cluster([]runtime.Object{hook,
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: "policy", OwnerReferences: []metav1.OwnerReference{{APIVersion: "policies.example.com/v1", Kind: "PolicyServer", Name: "main", Controller: &yes}}}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "hook"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "policy"}}, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod"}}},
		crashing("a"), healthy("b"), crashing("c"))
	b, err := c.AppsV1().Deployments("prod").Get(context.Background(), "b", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b.Status.Replicas = 1
	if _, err := c.AppsV1().Deployments("prod").UpdateStatus(context.Background(), b, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.ClearActions()
	groups := map[string]*metav1.APIResourceList{}
	for gvr, kind := range lists {
		if gvr.Group == "" || strings.HasSuffix(gvr.Group, "k8s.io") {
			continue
		}
		gv := gvr.GroupVersion().String()
		if groups[gv] == nil {
			groups[gv] = &metav1.APIResourceList{GroupVersion: gv}
			c.Resources = append(c.Resources, groups[gv])
		}
		groups[gv].APIResources = append(groups[gv].APIResources, metav1.APIResource{Name: gvr.Resource, Kind: strings.TrimSuffix(kind, "List"), Namespaced: true, Verbs: []string{"get", "list"}}, metav1.APIResource{Name: gvr.Resource + "/status", Kind: "x", Namespaced: true})
	}
	return c, dyn, newEngine(k8scollect.New(c).WithDynamic(dyn), gitopscollect.New(dyn))
}

func TestScanWithEverything(t *testing.T) {
	c, dyn, eng := everything(t)
	res, err := scan.Run(context.Background(), c, eng, scan.Options{Dynamic: dyn, Since: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	res.Text(&out)
	text := out.String()

	// Each problem has one place, and the types come in one order.
	at := -1
	for _, want := range []string{
		"5 problem(s): 2 broken workload(s), 1 failed update(s), 2 kind(s) of custom resources that are not ready",
		"kustomization/flux-system/apps\n",
		"2 risks, apart from what is broken:",
		"[high] validatingwebhookconfiguration/policy-guard\n",
		"next: repair policyserver/policy/main first, which is in the list above.",
		"[low] certificate/prod/web\n",
		"a scan never checks: Helm releases without Flux or Argo CD,",
	} {
		i := strings.Index(text, want)
		if i <= at {
			t.Fatalf("%q is missing or in the wrong place:\n%s", want, text)
		}
		at = i
	}
	if n := strings.Count(text, "certificate/prod/web"); n != 1 {
		t.Errorf("the certificate stands there %d times", n)
	}
	for _, it := range res.Items {
		if it.Error != "" || it.Who == nil {
			t.Errorf("%s: %s, who %+v", it.Target, it.Error, it.Who)
		}
	}
	if len(res.Unchecked) > 0 {
		t.Errorf("unchecked: %v", res.Unchecked)
	}

	// The same failed update from the side of the workload that it should change.
	i := slices.IndexFunc(res.Items, func(it scan.Item) bool { return it.Type == scan.TypeUpdate })
	one, err := eng.Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "b"}, Window: api.Since(30 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(one.EvidenceGaps, func(g model.EvidenceGap) bool {
		return g.Category == analyze.GapNotApplied && strings.HasSuffix(g.Description, res.Items[i].Cause)
	}) {
		t.Errorf("the scan says %q, the workload says %+v", res.Items[i].Cause, one.EvidenceGaps)
	}
}

// A list that several parts need is read once, however many workloads are broken.
func TestScanReadsASharedListOnce(t *testing.T) {
	c, dyn, eng := everything(t)
	if _, err := scan.Run(context.Background(), c, eng, scan.Options{Dynamic: dyn, Since: 30 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	calls, total := map[string]int{}, 0
	for _, a := range append(c.Actions(), dyn.Actions()...) {
		total++
		if a.GetVerb() == "list" {
			sel := ""
			if l, ok := a.(k8stesting.ListAction); ok {
				sel = l.GetListRestrictions().Fields.String()
			}
			calls[fmt.Sprintf("%s in %q %s", a.GetResource().Resource, a.GetNamespace(), sel)]++
		}
	}
	for what, n := range calls {
		if n > 1 {
			t.Errorf("%d x %s", n, what)
		}
	}
	// Two broken workloads, one update. More calls need a reason.
	if t.Logf("%d calls", total); total > 90 {
		t.Errorf("%d calls", total)
	}
	for _, once := range []string{"namespaces", "customresourcedefinitions", "applications", "certificates", "gateways", "validatingwebhookconfigurations"} {
		if n := calls[once+` in "" `]; n != 1 {
			t.Errorf("%s: %d lists", once, n)
		}
	}
	if n := calls[`events in "prod" `]; n != 1 {
		t.Errorf("events: %d lists", n)
	}
}

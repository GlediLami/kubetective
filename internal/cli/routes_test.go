package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

var old = metav1.NewTime(time.Now().Add(-time.Hour))

func ingress(name, class, service string, port int32) *netv1.Ingress {
	ing := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: name, CreationTimestamp: old},
		Spec: netv1.IngressSpec{
			TLS: []netv1.IngressTLS{{SecretName: name + "-tls"}},
			Rules: []netv1.IngressRule{{IngressRuleValue: netv1.IngressRuleValue{HTTP: &netv1.HTTPIngressRuleValue{Paths: []netv1.HTTPIngressPath{
				{Backend: netv1.IngressBackend{Service: &netv1.IngressServiceBackend{Name: service, Port: netv1.ServiceBackendPort{Number: port}}}}}}}}}}}
	if class != "" {
		ing.Spec.IngressClassName = &class
	}
	return ing
}

func class(name string) *netv1.IngressClass {
	return &netv1.IngressClass{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func object(apiVersion, kind, name string, spec, status map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "spec": spec, "status": status,
		"metadata": map[string]any{"namespace": "prod", "name": name, "creationTimestamp": old.UTC().Format(time.RFC3339)}}}
	return u
}

// dyn creates the objects through the API, because the fake client guesses the
// plural of Gateway wrong.
func dyn(t *testing.T, objs ...runtime.Object) *dynfake.FakeDynamicClient {
	t.Helper()
	c := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:   "GatewayList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}: "HTTPRouteList",
		{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}:         "CertificateList",
	})
	for _, o := range objs {
		u := o.(*unstructured.Unstructured)
		gvr := schema.GroupVersionResource{Group: u.GroupVersionKind().Group, Version: "v1", Resource: strings.ToLower(u.GetKind()) + "s"}
		if _, err := c.Resource(gvr).Namespace("prod").Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func condition(typ, status, reason, msg string) map[string]any {
	return map[string]any{"conditions": []any{map[string]any{"type": typ, "status": status, "reason": reason, "message": msg}}}
}

func TestRoutes(t *testing.T) {
	gw, cm := "gateway.networking.k8s.io/v1", "cert-manager.io/v1"
	route := func(svc, parent string) map[string]any {
		return map[string]any{"parentRefs": []any{map[string]any{"name": parent}}, "rules": []any{map[string]any{"backendRefs": []any{map[string]any{"name": svc, "port": int64(80)}}}}}
	}
	accepted := condition("Accepted", "True", "Accepted", "")
	served := map[string]any{"parents": []any{accepted}}
	gateway := object(gw, "Gateway", "public", map[string]any{"gatewayClassName": "shared"}, condition("Programmed", "True", "Programmed", ""))
	cert := func(ready string, until time.Time) *unstructured.Unstructured {
		st := condition("Ready", ready, "DoesNotExist", "issuer letsencrypt not found")
		if !until.IsZero() {
			st["notAfter"] = until.UTC().Format(time.RFC3339)
		}
		return object(cm, "Certificate", "web", map[string]any{"secretName": "web-tls"}, st)
	}
	cases := []struct {
		name         string
		kind, target string
		core         []runtime.Object
		ext          []runtime.Object
		want         string // part of the cause, or empty when nothing is wrong
	}{
		{"healthy", "ingress", "web", []runtime.Object{ingress("web", "nginx", "web", 80), class("nginx")}, nil, ""},
		{"no such service", "ingress", "web", []runtime.Object{ingress("web", "nginx", "wbe", 80), class("nginx")}, nil, "Service wbe, which does not exist"},
		{"no such port", "service", "web", []runtime.Object{ingress("web", "nginx", "web", 8080), class("nginx")}, nil, "port 8080 of Service web"},
		{"no such class", "deployment", "web", []runtime.Object{ingress("web", "traefik", "web", 80), class("nginx")}, nil, `class "traefik" does not exist`},
		{"no class at all", "ingress", "web", []runtime.Object{ingress("web", "", "web", 80), class("nginx")}, nil, "names no ingress class"},
		{"expired", "ingress", "web", []runtime.Object{ingress("web", "nginx", "web", 80), class("nginx")}, []runtime.Object{cert("False", time.Now().Add(-time.Hour))}, "Certificate web expired on"},
		{"never issued", "ingress", "web", []runtime.Object{ingress("web", "nginx", "web", 80), class("nginx")}, []runtime.Object{cert("False", time.Time{})}, "Certificate web was never issued"},
		{"renewal still has time", "ingress", "web", []runtime.Object{ingress("web", "nginx", "web", 80), class("nginx")}, []runtime.Object{cert("False", time.Now().Add(200*time.Hour))}, ""},
		{"gateway route works", "httproute", "web", nil, []runtime.Object{gateway, object(gw, "HTTPRoute", "web", route("web", "public"), served)}, ""},
		{"gateway route without service", "httproute", "web", nil, []runtime.Object{gateway, object(gw, "HTTPRoute", "web", route("wbe", "public"), served)}, "Service wbe, which does not exist"},
		{"no such gateway", "service", "web", nil, []runtime.Object{object(gw, "HTTPRoute", "web", route("web", "gone"), nil)}, "Gateway gone, which does not exist"},
		{"route refused", "httproute", "web", nil, []runtime.Object{gateway, object(gw, "HTTPRoute", "web", route("web", "public"), map[string]any{"parents": []any{condition("Accepted", "False", "NotAllowedByListeners", "wrong namespace")}})}, "Accepted=False (NotAllowedByListeners): wrong namespace"},
		{"nobody runs the gateway", "gateway", "public", nil, []runtime.Object{object(gw, "Gateway", "public", map[string]any{"gatewayClassName": "shared"}, condition("Accepted", "Unknown", "Pending", "Waiting for controller"))}, "no gateway controller handles it (class shared)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, ext := cluster(tc.core, healthy("web")), dyn(t, tc.ext...)
			svc, err := client.CoreV1().Services("prod").Get(context.Background(), "web", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			svc.Spec.Ports = []corev1.ServicePort{{Port: 80}}
			if _, err := client.CoreV1().Services("prod").Update(context.Background(), svc, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			d, err := client.AppsV1().Deployments("prod").Get(context.Background(), "web", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			d.Status.Replicas = 1
			if _, err := client.AppsV1().Deployments("prod").Update(context.Background(), d, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			eng := newEngine(k8scollect.New(client).WithDynamic(ext))
			res, err := eng.Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: tc.kind, Namespace: "prod", Name: tc.target}, Window: api.Since(30 * time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if len(res.Hypotheses) > 0 {
				got = res.Hypotheses[0].Claim
			}
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Errorf("cause %q, want %q", got, tc.want)
			}
			sr, err := scan.Run(context.Background(), client, eng, scan.Options{Dynamic: ext})
			if err != nil {
				t.Fatal(err)
			}
			if (len(sr.Items) > 0) != (tc.want != "") || len(sr.Unchecked) > 0 {
				t.Errorf("scan found %+v, unchecked %v", sr.Items, sr.Unchecked)
			}
		})
	}
}

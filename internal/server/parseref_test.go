package server

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

func TestParseRefForms(t *testing.T) {
	cases := []struct {
		raw, ns string
		want    model.ResourceRef
	}{
		{"deployment/checkout", "prod", model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
		{"deployment/prod/checkout", "", model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
		{"deployment/prod/checkout", "other", model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
		{"prod/deployment/checkout", "", model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
		{"prod/Pod/a", "", model.ResourceRef{Kind: "Pod", Namespace: "prod", Name: "a"}},
		// A namespace may be called like a kind. The kind comes first.
		{"pod/service/a", "", model.ResourceRef{Kind: "pod", Namespace: "service", Name: "a"}},
		{"kustomization/flux-system/apps", "", model.ResourceRef{Kind: "kustomization", Namespace: "flux-system", Name: "apps"}},
		{"flux-system/kustomization/apps", "", model.ResourceRef{Kind: "kustomization", Namespace: "flux-system", Name: "apps"}},
		{"app/deployment/web", "", model.ResourceRef{Kind: "deployment", Namespace: "app", Name: "web"}},
		{"app/argocd/web", "", model.ResourceRef{Kind: "app", Namespace: "argocd", Name: "web"}},
		{"node/worker-1", "prod", model.ResourceRef{Kind: "node", Name: "worker-1"}},
		{"no/worker-1", "", model.ResourceRef{Kind: "node", Name: "worker-1"}},
		{"deployment//checkout", "prod", model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
	}
	for _, c := range cases {
		got, err := parseRef(c.raw, c.ns)
		if err != nil || got != c.want {
			t.Errorf("parseRef(%q, %q) = %+v, %v, want %+v", c.raw, c.ns, got, err, c.want)
		}
	}
	for _, raw := range []string{"", "checkout", "/a", "pod/", "pod/prod/", "a/b/c/d"} {
		if got, err := parseRef(raw, "prod"); err == nil {
			t.Errorf("parseRef(%q) = %+v, want an error", raw, got)
		}
	}
	// The form incident records store must survive the round trip.
	ref := model.ResourceRef{Kind: "statefulset", Namespace: "db", Name: "pg"}
	if got, err := parseRef(ref.String(), ""); err != nil || got != ref {
		t.Errorf("round trip = %+v, %v", got, err)
	}
}

func TestMCPScan(t *testing.T) {
	const msg = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"scan","arguments":{"namespace":"prod"}}}`
	m := mcpTestServer(t)
	result := func() (string, bool) {
		res := call(t, m, msg)["result"].(map[string]any)
		return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"].(bool)
	}
	if text, isErr := result(); !isErr || !strings.Contains(text, "live cluster") {
		t.Errorf("without a cluster: %q, isError %v", text, isErr)
	}
	m.Scan = func(_ context.Context, ns string) (any, error) { return map[string]string{"scanned": ns}, nil }
	if text, isErr := result(); isErr || text != `{"scanned":"prod"}` {
		t.Errorf("scan = %q, isError %v", text, isErr)
	}
	m.Scan = func(context.Context, string) (any, error) { return nil, errors.New("forbidden") }
	if text, isErr := result(); !isErr || !strings.Contains(text, "forbidden") {
		t.Errorf("failed scan = %q, isError %v", text, isErr)
	}
}

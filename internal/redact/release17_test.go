package redact_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
)

// These fields hold kind/namespace/name or kind/name. The kind stays, because the next
// step names it, and the names go.
func TestObjectsInFactsKeepTheirKind(t *testing.T) {
	for key, val := range map[string]string{
		"issuer":               "clusterissuer/acme-ca",
		"scaled_down":          "deployment/acme-prod/acme-hook",
		"provisioner_workload": "deployment/acme-prod/acme-nfs",
		"scaled_to_zero":       "deployment/acme-api",
	} {
		inc := &model.Incident{ID: "i", Observations: []model.Observation{{ID: "o", Kind: "certificate.state",
			Resource: model.ResourceRef{Kind: "certificate", Namespace: "acme-prod", Name: "acme-web"},
			Payload:  map[string]any{key: val, "issuer_state": "not-ready"}}}}
		out, _ := redact.New(redact.Options{}).Incident(inc)
		b, _ := json.Marshal(out)
		kind, _, _ := strings.Cut(val, "/")
		p := out.Observations[0].Payload
		if got, _ := p[key].(string); !strings.HasPrefix(got, kind+"/") || strings.Contains(string(b), "acme") || p["issuer_state"] != "not-ready" {
			t.Errorf("%s: %s", key, b)
		}
	}
	// A record of v1.6 has the name alone.
	old := &model.Incident{ID: "i", Observations: []model.Observation{{ID: "o", Kind: "service.state", Payload: map[string]any{"scaled_to_zero": "acme-api"}}}}
	out, _ := redact.New(redact.Options{}).Incident(old)
	if b, _ := json.Marshal(out); strings.Contains(string(b), "acme") {
		t.Errorf("%s", b)
	}
}

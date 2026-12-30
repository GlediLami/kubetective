package redact_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
)

// The message of an update names objects that stand nowhere else in the record.
func TestNamesInTheMessageOfAnUpdate(t *testing.T) {
	inc := &model.Incident{ID: "i", Meta: model.IncidentMeta{Target: "kustomization/acme-flux/acme-apps"}, Observations: []model.Observation{{
		ID: "1", Kind: "gitops.update", Resource: model.ResourceRef{Kind: "kustomization", Namespace: "acme-flux", Name: "acme-apps"},
		Payload: map[string]any{"state": "failed", "reason": "HealthCheckFailed", "revision": "main@sha1:abc", "applied_revision": "main@sha1:abd",
			"message":       "timeout waiting for: [Deployment/acme-prod/acme-api status: 'InProgress'] and 'acme-ns/acme-chart' of release acme-prod/acme-shop",
			"source_object": "gitrepository/acme-flux/acme-git", "waits_for": "kustomization/acme-flux/acme-infra"},
	}}}
	out, _ := redact.New(redact.Options{}).Incident(inc)
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "acme") || strings.Contains(string(b), "sha1") {
		t.Errorf("a name is left: %s", b)
	}
	f := analyze.FailedUpdate(out.Observations[0])
	if f.Class != analyze.UpdateHealth || f.Object.Kind != "deployment" || !strings.HasPrefix(f.Object.Name, "workload-") {
		t.Errorf("the verdict changed: %+v", f)
	}
}

// The state of a workload carries the failed update too, and a webhook names what is
// behind its Service.
func TestNamesInsideOfOtherFacts(t *testing.T) {
	inc := &model.Incident{ID: "i", Meta: model.IncidentMeta{Target: "deployment/acme-prod/acme-api"}, Observations: []model.Observation{{
		ID: "1", Kind: "gitops.state", Resource: model.ResourceRef{Kind: "kustomization", Namespace: "acme-flux", Name: "acme-apps"},
		Payload: map[string]any{"controller": "flux", "update": map[string]any{"state": "failed", "reason": "ReconciliationFailed", "source_object": "gitrepository/acme-flux/acme-git",
			"message": "Service/acme-ns/acme-other dry-run failed (Invalid)"}},
	}, {
		ID: "2", Kind: "webhook.state", Resource: model.ResourceRef{Kind: "validatingwebhookconfiguration", Name: "acme-guard"},
		Payload: map[string]any{"backed_by": []any{"policyserver/acme-policy/acme-main"}},
	}}}
	out, _ := redact.New(redact.Options{}).Incident(inc)
	if b, _ := json.Marshal(out); strings.Contains(string(b), "acme") {
		t.Errorf("a name is left: %s", b)
	}
}

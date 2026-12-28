package service

import (
	"context"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

func cobs(kind string, res model.ResourceRef, ts time.Time, payload map[string]any) model.Observation {
	return collect.NewObservation(kind, model.SourceRef{System: "test"}, ts, res, payload, 1.0)
}

// Empty endpoints only indict the selector when there are healthy pods that
// should have been selected. With every pod down, the empty endpoint list is a
// consequence of the pods. It stays a finding and is not offered as a cause.
func TestServiceIsNotTheCauseWhenPodsFail(t *testing.T) {
	svc := model.ResourceRef{Kind: "service", Namespace: "prod", Name: "checkout"}
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	svcObs := cobs("service.state", svc, base, map[string]any{
		"ready_endpoints": int64(0),
		"total_endpoints": int64(0),
		"selector":        map[string]string{"app": "checkout"},
	})

	// Healthy pods present: the selector is genuinely suspect.
	healthy := &analyze.AnalysisInput{Observations: []model.Observation{
		svcObs,
		cobs("pod.state", model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "checkout-a"}, base, map[string]any{"phase": "Running"}),
		cobs("pod.state", model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "checkout-b"}, base, map[string]any{"phase": "Running"}),
	}}
	// Every pod down: the empty endpoints follow from that, not the selector.
	broken := &analyze.AnalysisInput{Observations: []model.Observation{
		svcObs,
		cobs("pod.state", model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "checkout-a"}, base, map[string]any{"phase": "Pending"}),
		cobs("pod.state", model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "checkout-b"}, base, map[string]any{"phase": "Pending"}),
	}}

	_, hs, _, err := New().Analyze(context.Background(), healthy)
	if err != nil || len(hs) != 1 {
		t.Fatalf("healthy: %v, hypotheses=%d", err, len(hs))
	}
	fs, hs2, _, err := New().Analyze(context.Background(), broken)
	if err != nil || len(fs) != 1 || len(hs2) != 0 {
		t.Fatalf("broken: %v, findings=%d, hypotheses=%d, want one finding and no cause", err, len(fs), len(hs2))
	}
}

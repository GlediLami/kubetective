package probe

import (
	"context"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

// An application that never opened its port proves no slowness. Only a log that
// stops in the middle of some work does.
func TestSlowStartNeedsASignOfProgress(t *testing.T) {
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "shop-1"}
	answer := "dial tcp 10.0.0.3:80: connect: connection refused"
	run := func(line string) model.Hypothesis {
		obs := func(id, kind string, p map[string]any) model.Observation {
			return model.Observation{ID: id, Kind: kind, Resource: pod, Payload: p}
		}
		_, hs, _, err := New().Analyze(context.Background(), &analyze.AnalysisInput{Observations: []model.Observation{
			obs("1", "container.spec", map[string]any{"container": "app", "probes": []map[string]any{{"type": "liveness", "budget_seconds": 6}}}),
			obs("2", "container.waiting", map[string]any{"container": "app", "reason": "CrashLoopBackOff", "last_exit_code": 0}),
			obs("3", "event.recorded", map[string]any{"reason": "Unhealthy", "count": 12, "message": "Liveness probe failed: " + answer}),
			obs("4", "event.recorded", map[string]any{"reason": "Killing", "count": 6, "message": "Container app failed liveness probe, will be restarted"}),
			obs("5", "log.snippet", map[string]any{"container": "app", "lines": []string{line}}),
		}})
		if err != nil || len(hs) != 1 {
			t.Fatalf("%v, %v", hs, err)
		}
		return hs[0]
	}
	slow := run("loading index")
	for _, line := range []string{"loading index", "Applying migration 12 of 40", "2026-12-30 restoring snapshot: 45%", "Downloading model weights"} {
		if h := run(line); !strings.Contains(h.Claim, "needs longer to start") || strings.Contains(h.Claim, "never opens") {
			t.Errorf("%q: %s", line, h.Claim)
		}
	}
	for _, line := range []string{"started", "server started on :8080", "ready", "starting", "loaded 40 plugins", "worker idle, 100% done", "disk usage 45%"} {
		h := run(line)
		if !strings.Contains(h.Claim, "Either the application needs longer to start, or it never opens that port") || !strings.Contains(h.Claim, line) || strings.Contains(h.ClaimNoLog, line) {
			t.Errorf("%q: %s", line, h.Claim)
		}
		if h.Score.Score >= slow.Score.Score {
			t.Errorf("%q: %.2f is as certain as a log that shows progress (%.2f)", line, h.Score.Score, slow.Score.Score)
		}
	}
	answer = "HTTP probe failed with statuscode: 503" // the port is open
	if h := run("started"); strings.Contains(h.Claim, "port") || !strings.Contains(h.Claim, "or it never becomes healthy") {
		t.Error(h.Claim)
	}
}

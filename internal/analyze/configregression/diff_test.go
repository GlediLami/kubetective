package configregression

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

var (
	t0  = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	api = model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}
	pod = model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-1"}
)

func commitAt(sha string, before time.Duration, read bool, changes ...map[string]any) model.Observation {
	p := map[string]any{"sha": sha, "message": sha}
	if read {
		p["diff_read"], p["changes"] = true, changes
	}
	return model.Observation{ID: sha, Kind: "git.commit", Resource: api, Timestamp: t0.Add(-before), Payload: p}
}

func limit(from, to string) map[string]any {
	return map[string]any{"container": "app", "field": "memory limit", "from": from, "to": to}
}

func run(t *testing.T, reason string, obs ...model.Observation) *model.Hypothesis {
	t.Helper()
	obs = append(obs, model.Observation{ID: "dead", Kind: "container.terminated", Resource: pod, Timestamp: t0, Payload: map[string]any{"reason": reason, "exit_code": 1}})
	_, hs, _, err := New().Analyze(context.Background(), &analyze.AnalysisInput{Observations: obs})
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) == 0 {
		return nil
	}
	return &hs[0]
}

func TestDiffDecides(t *testing.T) {
	base := run(t, "OOMKilled", commitAt("plain", 5*time.Minute, false))
	lowered := run(t, "OOMKilled", commitAt("lower", 5*time.Minute, true, limit("1Gi", "256Mi")))
	raised := run(t, "OOMKilled", commitAt("raise", 5*time.Minute, true, limit("256Mi", "1Gi")))
	replicas := run(t, "OOMKilled", commitAt("scale", 5*time.Minute, true, map[string]any{"field": "replicas", "from": "1", "to": "2"}))
	env := run(t, "OOMKilled", commitAt("env", 5*time.Minute, true, map[string]any{"field": "env", "env": "CACHE"}))
	if lowered.Score.Margin <= base.Score.Margin || !strings.Contains(lowered.Claim, "memory limit of app: 1Gi to 256Mi") {
		t.Errorf("a lowered limit explains an OOM kill: %v vs %v, %s", lowered.Score.Margin, base.Score.Margin, lowered.Claim)
	}
	if env.Score.Margin != base.Score.Margin {
		t.Errorf("an env change proves nothing either way: %v vs %v", env.Score.Margin, base.Score.Margin)
	}
	for _, h := range []*model.Hypothesis{raised, replicas} {
		if h.Score.Margin > base.Score.Margin-40 {
			t.Errorf("%s does not explain an OOM kill: %v vs %v", h.Claim, h.Score.Margin, base.Score.Margin)
		}
	}
	if h := run(t, "OOMKilled", commitAt("comment", 5*time.Minute, true)); h != nil {
		t.Errorf("a commit that changes nothing is blamed: %s", h.Claim)
	}
}

func TestTheRightCommitIsBlamed(t *testing.T) {
	h := run(t, "OOMKilled",
		commitAt("comment", time.Minute, true),
		commitAt("newer", 2*time.Minute, true, map[string]any{"field": "env", "env": "X"}),
		commitAt("culprit", 6*time.Minute, true, limit("none", "64Mi")))
	if h == nil || !strings.Contains(h.Claim, "culprit") {
		t.Fatalf("blamed %+v", h)
	}
	// Two days old, it no longer wins over a fresh change.
	h = run(t, "OOMKilled", commitAt("newer", 2*time.Minute, true, map[string]any{"field": "env", "env": "X"}), commitAt("old", 48*time.Hour, true, limit("1Gi", "64Mi")))
	if !strings.Contains(h.Claim, "newer") {
		t.Errorf("blamed %s", h.Claim)
	}
}

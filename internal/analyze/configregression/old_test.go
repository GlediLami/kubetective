package configregression

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

func TestOldCommitIsNotLinkedByTimeAlone(t *testing.T) {
	onset := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-1"}
	deploy := model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}
	run := func(commitAge, rolloutAge time.Duration, changes []any) (old, mechanism bool) {
		commit := map[string]any{"sha": "abc", "message": "api: change"}
		if changes != nil {
			commit["diff_read"], commit["changes"] = true, changes
		}
		obs := []model.Observation{
			{ID: "c", Kind: "git.commit", Resource: pod, Timestamp: onset.Add(-commitAge), Payload: commit},
			{ID: "t", Kind: "container.terminated", Resource: pod, Timestamp: onset, Payload: map[string]any{"container": "api", "reason": "OOMKilled", "exit_code": 137}},
		}
		if rolloutAge > 0 {
			obs = append(obs, model.Observation{ID: "r", Kind: "rollout.changed", Resource: deploy, Timestamp: onset.Add(-rolloutAge), Payload: map[string]any{}})
		}
		_, hs, _, err := New().Analyze(context.Background(), &analyze.AnalysisInput{Observations: obs})
		if err != nil || len(hs) != 1 {
			t.Fatalf("hypotheses %v, err %v", hs, err)
		}
		for _, l := range hs[0].Score.Lines {
			old = old || strings.HasSuffix(l.EvidenceID, ".old")
			mechanism = mechanism || strings.HasSuffix(l.EvidenceID, ".symptom")
		}
		return old, mechanism
	}
	lower := []any{map[string]any{"field": "memory limit", "container": "api", "from": "1Gi", "to": "64Mi"}}
	for name, tc := range map[string]struct {
		commit, rollout time.Duration
		changes         []any
		old             bool
	}{
		"fresh commit":                  {10 * time.Minute, 0, nil, false},
		"old commit":                    {52 * time.Minute, 0, nil, true},
		"old commit, deployed just now": {5 * time.Hour, 5 * time.Minute, nil, false},
		"old commit, old rollout":       {5 * time.Hour, 4 * time.Hour, nil, true},
		"old commit that explains it":   {5 * time.Hour, 0, lower, false},
	} {
		if old, mech := run(tc.commit, tc.rollout, tc.changes); old != tc.old || mech == tc.old {
			t.Errorf("%s: old %v, mechanism %v", name, old, mech)
		}
	}
}

package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The docs promise that the model never sees logs, secrets or addresses. Claims
// and labels quote event messages, so they are the way in.
func TestDigestIsRedacted(t *testing.T) {
	const secret = "password=hunter2hunter2 at postgres://u:p@db.internal/x from 10.1.2.3 as ops@example.com"
	res := &api.InvestigationResult{
		Incident: &model.IncidentSummary{},
		Hypotheses: []model.Hypothesis{{Claim: "Pod cannot be scheduled: " + secret, Score: &model.ScoreBreakdown{Lines: []model.ScoreLine{
			{Label: "scheduler: " + secret, EvidenceID: "scheduling.api.message"},
			{Label: `log: "customer 4711 not found"`, EvidenceID: "crashloop.api.logs"},
			{Label: `its last log line: "customer 4711 not found"`, EvidenceID: "initblocked.api.log"},
		}}}},
		Changes:      []model.Change{{Description: "commit 1: " + secret}},
		EvidenceGaps: []model.EvidenceGap{{Description: "collector failed: " + secret}},
		Timeline:     []model.TimelineEvent{{Observation: model.Observation{Kind: "log.snippet", Payload: map[string]any{"reason": "customer 4711"}}}},
	}
	b, err := json.Marshal(BuildDigest(res, 5, 5, 5))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"hunter2", "db.internal", "10.1.2.3", "ops@example.com", "4711"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("digest contains %q: %s", leak, b)
		}
	}
	if !strings.Contains(string(b), "Pod cannot be scheduled") {
		t.Errorf("digest lost the claim: %s", b)
	}
}

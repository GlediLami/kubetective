package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

// A record or a log line can come from anywhere. Printing it must not move the
// cursor, change the title of the window or turn the text around.
func TestRenderDropsControlCharacters(t *testing.T) {
	const evil = "x\x1b[2J\x1b]0;pwn\x07\u009b31m\u202ey\r\nz"
	target := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: evil}
	for name, res := range map[string]*api.InvestigationResult{
		"verdict": {
			Incident:        &model.IncidentSummary{Target: target, Status: string(model.StatusLikely), Confidence: 0.9},
			Hypotheses:      []model.Hypothesis{{Claim: "log says " + evil, Status: model.StatusLikely, Score: &model.ScoreBreakdown{Score: 0.9, Lines: []model.ScoreLine{{Label: evil, Delta: 1}}}}},
			EvidenceGaps:    []model.EvidenceGap{{Category: model.GapPermission, Expected: evil, Description: evil}},
			Recommendations: []model.Recommendation{{Action: evil}},
			Meta:            model.ResultMeta{RecordID: evil, Cluster: evil},
		},
		"not found": {
			Incident:     &model.IncidentSummary{Target: target, Status: model.StatusNoData},
			EvidenceGaps: []model.EvidenceGap{{Category: model.GapNotFound, Description: target.String() + " does not exist"}},
		},
	} {
		var b bytes.Buffer
		if err := renderText(&b, res, nil); err != nil {
			t.Fatal(err)
		}
		for where, s := range map[string]string{"text": b.String(), "reply": report.Plain(res)} {
			if s == "" || strings.ContainsAny(s, "\x1b\x07\r\u009b\u202e") {
				t.Errorf("%s, %s: %q", name, where, s)
			}
		}
		if name == "verdict" && !strings.Contains(b.String(), "INCIDENT: pod/prod/x[2J]0;pwn31my z") {
			t.Errorf("the card is broken: %s", &b)
		}
	}
}

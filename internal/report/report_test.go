package report

import (
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func hostile() *api.InvestigationResult {
	return &api.InvestigationResult{
		Incident: &model.IncidentSummary{
			Target: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "a"},
			Status: "OOMKILLED", Severity: model.SevHigh, Confidence: 0.91,
		},
		Hypotheses: []model.Hypothesis{{
			Claim: "commit (@everyone see [here](http://evil.example/x) <img src=x>\n# heading) | password=hunter2",
			Score: &model.ScoreBreakdown{Score: 0.91, Lines: []model.ScoreLine{{Label: "OOMKilled ×3", Delta: 30}, {Label: "node pressure", Delta: -20}}},
		}},
		SeenBefore: []model.PastIncident{{At: time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC), SameWorkload: true, Resolution: &model.Resolution{Note: "rolled back 9f2c1a7"}}},
		Dependents: []model.Dependent{{Workload: "front", Service: "a", Failing: true}},
	}
}

func TestMarkdown(t *testing.T) {
	var b strings.Builder
	if err := Markdown(&b, hostile()); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"ROOT CAUSE", "### EVIDENCE", "- ✓ OOMKilled ×3 (+30)", "- ✗ node pressure (-20)", "| OOMKILLED | HIGH | 91% |",
		"same cause on 3 Nov 2026, fixed by: rolled back 9f2c1a7", "front calls service a (failing too)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, bad := range []string{"@everyone", "](http", "<img", "\n# heading", "hunter2"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q got through:\n%s", bad, out)
		}
	}
}

func TestUnknownIsSpelledOut(t *testing.T) {
	res := &api.InvestigationResult{Incident: &model.IncidentSummary{Status: model.StatusUnknown, Severity: model.SevHigh, Unexplained: []string{"pod/prod/a is not ready"}}}
	var b strings.Builder
	_ = Markdown(&b, res)
	if !strings.Contains(b.String(), "**Unknown.**") || !strings.Contains(b.String(), "pod/prod/a is not ready") {
		t.Errorf("markdown:\n%s", b.String())
	}
	if !strings.Contains(Plain(res), "cause unknown") {
		t.Errorf("plain:\n%s", Plain(res))
	}
}

func TestPlain(t *testing.T) {
	out := Plain(hostile())
	if strings.Contains(out, "hunter2") || !strings.Contains(out, "Seen before: same cause on 3 Nov 2026") {
		t.Errorf("plain:\n%s", out)
	}
}

func TestPastSaysWhatWasTried(t *testing.T) {
	at := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	tried := &model.Resolution{Note: "rolled back deployment/x to revision 3"}
	for _, c := range []struct {
		p    model.PastIncident
		want string
	}{
		{model.PastIncident{At: at, SameWorkload: true, Tried: tried},
			"same cause on 3 Nov 2026, tried before: rolled back deployment/x to revision 3, and it came back"},
		{model.PastIncident{At: at, Target: "deployment/prod/y", Tried: tried},
			"deployment/prod/y had the same cause on 3 Nov 2026, tried there: rolled back deployment/x to revision 3, not known to have helped"},
		{model.PastIncident{At: at, SameWorkload: true, Tried: tried, Resolution: &model.Resolution{Note: "raised the limit"}},
			"same cause on 3 Nov 2026, fixed by: raised the limit"},
	} {
		if got := Past(c.p); got != c.want {
			t.Errorf("got  %s\nwant %s", got, c.want)
		}
	}
}

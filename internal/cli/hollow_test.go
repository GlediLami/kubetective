package cli

import (
	"context"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/pkg/api"
)

// hollowRE matches a sentence that announces a reason and has none.
var hollowRE = regexp.MustCompile(`:\s*$|:\s*[.,;)]|\(\s*\)|\s\.(\s|$)|\s,|%!|<nil>|  `)

// claimsRE matches what only the message of the event can show.
var claimsRE = regexp.MustCompile(`have no room|ask for less in the pod$|volume or ephemeral-storage limit|still holds the volume|no scheduler has looked`)

// An API object may leave its reason and message empty. No sentence may then end where
// the reason should be, and none may say something in its place that no fact shows.
func TestNoSentenceWithAnEmptyReason(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join("../../scenarios", "*", "record.jsonl"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no scenarios: %v", err)
	}
	for _, path := range dirs {
		name := filepath.Base(filepath.Dir(path))
		for _, blank := range [][]string{{"message"}, {"message", "reason"}, {"message", "last_reason", "failing_reason", "gate_message"}} {
			inc, err := record.NewStore(filepath.Dir(path)).Load("record")
			if err != nil {
				t.Fatal(err)
			}
			obs := inc.Observations
			for i := range obs {
				p := map[string]any{}
				for k, v := range obs[i].Payload {
					p[k] = v
				}
				for _, k := range blank {
					// The reason of an event is its name, and is always there.
					if _, ok := p[k].(string); ok && !(k == "reason" && obs[i].Kind == "event.recorded") {
						p[k] = ""
					}
				}
				obs[i].Payload = p
			}
			res, err := newEngine(record.NewReplayCollector(obs)).Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "pod", Name: "scenario"}, Scope: api.ScopeOptions{Logs: true}})
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range sentences(res) {
				if len(blank) == 2 && claimsRE.MatchString(s) {
					t.Errorf("%s: %q says more than the record does", name, s)
				}
				if hollowRE.MatchString(s) {
					t.Errorf("%s without %v: %q", name, blank, s)
				}
			}
		}
	}
}

func sentences(res *api.InvestigationResult) []string {
	out := []string{res.Incident.Note}
	out = append(out, res.Incident.Unexplained...)
	for _, h := range res.Hypotheses {
		out = append(out, h.Claim, h.ClaimNoLog)
		if h.Status != model.StatusLikely || h.Score == nil {
			continue
		}
		for _, l := range h.Score.Lines {
			out = append(out, l.Label)
		}
	}
	if res.Who != nil {
		out = append(out, res.Who.Reason)
	}
	for _, r := range res.Recommendations {
		out = append(out, r.Action, r.Reason)
	}
	return out
}

package benchmark

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/pkg/api"
)

// TestEvidenceIsTraceable: every line of every score must lead to at least one
// recorded fact. A line nobody can check is a claim, not evidence.
func TestEvidenceIsTraceable(t *testing.T) {
	dirs, err := filepath.Glob("../../scenarios/*/record.jsonl")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no scenarios: %v", err)
	}
	lines := 0
	for _, path := range dirs {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		inc, err := record.Read(f, path)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		inv := contractFactory(record.NewReplayCollector(inc.Observations))
		res, err := inv.Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "pod", Name: "scenario"}})
		if err != nil {
			t.Fatal(err)
		}
		known := map[string]bool{}
		for _, o := range res.Observations {
			known[o.ID] = true
		}
		byID := map[string]model.Evidence{}
		for _, e := range res.Evidence {
			byID[e.ID] = e
		}
		for _, h := range res.Hypotheses {
			for _, l := range h.Score.Lines {
				if l.EvidenceID == "" {
					continue
				}
				lines++
				e := byID[l.EvidenceID]
				if len(e.Facts) == 0 {
					t.Errorf("%s: %q (%s) has no fact behind it", filepath.Base(filepath.Dir(path)), l.Label, l.EvidenceID)
				}
				for _, id := range e.Facts {
					if !known[id] {
						t.Errorf("%s: %s points to unknown fact %s", path, l.EvidenceID, id)
					}
				}
			}
		}
	}
	if lines < 100 {
		t.Errorf("only %d score lines checked", lines)
	}
}

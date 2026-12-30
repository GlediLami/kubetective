package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/pkg/api"
)

func replayed(t *testing.T, scenario string) *api.InvestigationResult {
	t.Helper()
	f, err := os.Open(filepath.Join("../../scenarios", scenario, "record.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	inc, err := record.Read(f, scenario)
	if err != nil {
		t.Fatal(err)
	}
	res, err := replay(t.Context(), inc)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// The default report fits on one screen of 80 columns for every scenario.
func TestShortReportFitsOneScreen(t *testing.T) {
	dirs, _ := filepath.Glob("../../scenarios/*/record.jsonl")
	if len(dirs) < 90 {
		t.Fatalf("%d scenarios", len(dirs))
	}
	for _, d := range dirs {
		name := filepath.Base(filepath.Dir(d))
		var b bytes.Buffer
		if err := renderShort(&b, replayed(t, name), nil); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(b.String()), "\n")
		if len(lines) > 24 {
			t.Errorf("%s: %d lines\n%s", name, len(lines), b.String())
		}
		for _, l := range lines {
			if len([]rune(l)) > shortWidth && strings.Contains(strings.TrimSpace(l), " ") && !strings.HasPrefix(l, "CHECK: ") {
				t.Errorf("%s: %d columns: %s", name, len([]rune(l)), l)
			}
		}
	}
}

func TestShortReport(t *testing.T) {
	res := replayed(t, "missing-configmap-key")
	res.Meta.RecordID = "/x/incidents/incident-1-pay.jsonl"
	res.EvidenceGaps = append(res.EvidenceGaps, model.EvidenceGap{Category: model.GapPermission, Expected: "events", Description: "events: forbidden"})
	var short, long bytes.Buffer
	if err := renderReport(&short, false, res, nil); err != nil {
		t.Fatal(err)
	}
	if err := renderReport(&long, true, res, nil); err != nil {
		t.Fatal(err)
	}
	at := 0
	for _, want := range []string{
		"deployment/prod/pay: MISSINGCONFIG, high", "\nCAUSE: Missing key \"LOG_LEVEL\"", "\nWHO ACTS: workload owner.", "\nFACTS:\n  + kubelet",
		"\nNEXT: add LOG_LEVEL to ConfigMap pay-config\n", "\nCHECK: kubectl rollout status deployment/pay -n prod\n", "\nNOT CHECKED: ", "events",
		"\nRECORD: incident-1-pay\n", "kubetective replay incident-1-pay --details",
	} {
		i := strings.Index(short.String()[at:], want)
		if i < 0 {
			t.Fatalf("no %q after byte %d:\n%s", want, at, short.String())
		}
		at += i
	}
	for _, only := range []string{"TIMELINE", "WHAT CHANGED", "RELATIONSHIPS"} {
		if strings.Contains(short.String(), only) || !strings.Contains(long.String(), only) {
			t.Errorf("%s belongs into --details", only)
		}
	}
}

// Short must not mean that a problem looks like good news.
func TestShortReportWithoutAVerdict(t *testing.T) {
	show := func(res *api.InvestigationResult) string {
		var b bytes.Buffer
		if err := renderShort(&b, res, nil); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if got := show(replayed(t, "unexplained-not-ready")); !strings.Contains(got, "CAUSE: Unknown") || !strings.Contains(got, "WHO ACTS: unclear") || strings.Contains(got, "Nothing wrong") {
		t.Errorf("unexplained:\n%s", got)
	}
	if got := show(replayed(t, "healthy")); !strings.Contains(got, "Nothing wrong was found.") || strings.Contains(got, "WHO ACTS") || strings.Contains(got, "CHECK: ") {
		t.Errorf("healthy:\n%s", got)
	}
	blind := &api.InvestigationResult{Incident: &model.IncidentSummary{Target: model.ResourceRef{Kind: "pod", Name: "x"}, Status: model.StatusNoData}}
	if got := show(blind); !strings.Contains(got, "NO VERDICT") || strings.Contains(got, "Nothing wrong") {
		t.Errorf("no data:\n%s", got)
	}
}

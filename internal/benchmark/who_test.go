package benchmark

import (
	"path/filepath"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

func TestGradeWho(t *testing.T) {
	who := func(s model.Side) *model.Who { return &model.Who{Side: s} }
	for name, tc := range map[string]struct {
		want string
		got  *model.Who
		is   WhoVerdict
	}{
		"no expectation":                  {"", who(model.SidePlatform), ""},
		"the right side":                  {"workload", who(model.SideWorkload), WhoRight},
		"too careful":                     {"workload", who(model.SideUnclear), WhoUnclear},
		"the wrong side":                  {"workload", who(model.SidePlatform), WhoWrong},
		"blame where nobody can know":     {"unclear", who(model.SideWorkload), WhoWrong},
		"unclear is right":                {"unclear", who(model.SideUnclear), WhoRight},
		"nothing is wrong":                {"none", nil, WhoRight},
		"nothing is wrong, and an answer": {"none", who(model.SideUnclear), WhoWrong},
		"no answer for an incident":       {"platform", nil, WhoWrong},
	} {
		if got := gradeWho(tc.want, tc.got); got != tc.is {
			t.Errorf("%s: %q, want %q", name, got, tc.is)
		}
	}
	wrong, careful := Result{Advisory: true, Who: WhoWrong}, Result{Passed: true, Who: WhoUnclear}
	if !wrong.GateFailed() || careful.GateFailed() {
		t.Error("only a wrong answer fails the gate, also in an advisory scenario")
	}
}

// Every scenario says who has to act.
func TestScenariosSayWho(t *testing.T) {
	known := map[string]bool{noSide: true}
	for _, s := range model.Sides {
		known[string(s)] = true
	}
	for _, sc := range allScenarios(t) {
		if !known[sc.GroundTruth.Who] {
			t.Errorf("%s: who = %q", sc.Name, sc.GroundTruth.Who)
		}
	}
}

func allScenarios(t *testing.T) []*Scenario {
	t.Helper()
	paths, err := filepath.Glob("../../scenarios/*/scenario.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no scenarios: %v", err)
	}
	var out []*Scenario
	for _, p := range paths {
		sc, err := LoadScenario(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, sc)
	}
	return out
}

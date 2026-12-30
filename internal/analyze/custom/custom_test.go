package custom

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

const good = `rules:
  - id: vault-sealed
    title: Vault is sealed
    cause: Vault is sealed, so {name} cannot read its secrets
    action: Unseal Vault
    severity: critical
    when:
      - {kind: log.snippet, field: lines, matches: "(?i)vault is sealed"}
      - {kind: node.condition, field: reason, equals: KubeletReady, weight: contextual, anywhere: true}
    unless:
      - {kind: container.terminated, field: reason, equals: OOMKilled}
`

func obs(kind, rkind, name string, p map[string]any) model.Observation {
	return model.Observation{ID: kind + name, Kind: kind, Resource: model.ResourceRef{Kind: rkind, Namespace: "prod", Name: name}, Payload: p}
}

func TestRule(t *testing.T) {
	rules, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	log := obs("log.snippet", "pod", "api-1", map[string]any{"lines": []any{"start", "error: Vault is sealed, password=hunter2"}})
	node := obs("node.condition", "node", "n1", map[string]any{"reason": "KubeletReady"})
	run := func(list ...model.Observation) []model.Hypothesis {
		_, hs, evs, err := rules[0].Analyze(context.Background(), &analyze.AnalysisInput{Observations: list})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			if len(e.Facts) == 0 {
				t.Errorf("%s leads to no fact", e.ID)
			}
			if strings.Contains(e.Claim, "hunter2") {
				t.Errorf("a password is in the evidence: %s", e.Claim)
			}
		}
		return hs
	}
	hs := run(log, node)
	if len(hs) != 1 || hs[0].Claim != "Vault is sealed, so api-1 cannot read its secrets" || hs[0].Action != "Unseal Vault" || hs[0].Score.Score < 0.9 {
		t.Fatalf("%+v", hs)
	}
	if !strings.HasSuffix(hs[0].Evidence[0], ".log") {
		t.Errorf("log evidence must be recognisable: %s", hs[0].Evidence[0])
	}
	if hs := run(log); len(hs) != 0 {
		t.Error("every condition has to hold")
	}
	if hs := run(log, node, obs("container.terminated", "pod", "api-1", map[string]any{"reason": "OOMKilled"})); len(hs) != 0 {
		t.Error("unless was ignored")
	}
	if hs := run(log, node, obs("container.terminated", "pod", "other", map[string]any{"reason": "OOMKilled"})); len(hs) != 1 {
		t.Error("another pod must not switch the rule off")
	}
}

func TestConditions(t *testing.T) {
	o := obs("container.waiting", "pod", "p", map[string]any{"restarts": float64(7), "reason": "CrashLoopBackOff", "backends": []any{map[string]any{"service": "db"}}})
	for cond, want := range map[string]bool{
		"field: restarts, above: 5":           true,
		"field: restarts, above: 7":           false,
		"field: restarts, below: 8":           true,
		"field: restarts, equals: 7":          true,
		"field: reason, contains: Loop":       true,
		"field: reason, equals: CrashLoop":    false,
		"field: reason, above: 1":             false,
		"field: backends.service, equals: db": true,
		"field: nothing":                      false,
		"field: reason":                       true,
		"weight: strong":                      true,
	} {
		rules, err := Parse([]byte("rules: [{id: a, cause: c, when: [{kind: container.waiting, " + cond + "}]}]"))
		if err != nil {
			t.Fatalf("%s: %v", cond, err)
		}
		if got := rules[0].Supports(o); got != want {
			t.Errorf("%s: %v", cond, got)
		}
	}
}

func TestMistakesAreErrors(t *testing.T) {
	for text, want := range map[string]string{
		"": "no rules found",
		"rules: [{id: A b, cause: c, when: [{kind: pod.state}]}]":                                 "id must be",
		"rules: [{id: a, when: [{kind: pod.state}]}]":                                             "cause is missing",
		"rules: [{id: a, cause: c}]":                                                              "at least one condition",
		"rules: [{id: a, cause: c, when: [{kind: pod.stat}]}]":                                    "unknown kind",
		"rules: [{id: a, cause: c, when: [{kind: pod.state, field: x, matchs: y}]}]":              "matchs",
		"rules: [{id: a, cause: c, when: [{kind: pod.state, field: x, matches: '('}]}]":           "missing closing",
		"rules: [{id: a, cause: c, when: [{kind: pod.state, equals: x}]}]":                        "field is missing",
		"rules: [{id: a, cause: c, when: [{kind: pod.state, field: x, equals: y, contains: z}]}]": "use one of",
		"rules: [{id: a, cause: c, when: [{kind: pod.state, weight: huge}]}]":                     "unknown weight",
		"rules: [{id: a, cause: c, severity: bad, when: [{kind: pod.state}]}]":                    "unknown severity",
		"rules: [{id: a, cause: c, when: [{kind: pod.state, anywhere: true}]}]":                   "first condition",
	} {
		if _, err := Parse([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\n got %v, want %q", text, err, want)
		}
	}
	dir := t.TempDir()
	for _, f := range []string{"a.yaml", "b.yml"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(good), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "is already in") {
		t.Errorf("duplicate ids: %v", err)
	}
	if rules, err := Load(filepath.Join(dir, "a.yaml")); err != nil || len(rules) != 1 {
		t.Errorf("%v %v", rules, err)
	}
	if _, err := Load(t.TempDir()); err == nil {
		t.Error("an empty directory is a mistake")
	}
}

// TestDocs: every example in docs/rules.md is a valid rule file.
func TestDocs(t *testing.T) {
	b, err := os.ReadFile("../../../docs/rules.md")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for i, part := range strings.Split(string(b), "```yaml\n") {
		if i == 0 {
			continue
		}
		n++
		if _, err := Parse([]byte(strings.SplitN(part, "```", 2)[0])); err != nil {
			t.Errorf("example %d: %v", n, err)
		}
	}
	if n < 3 {
		t.Errorf("found %d examples", n)
	}
}

// A rule can say who has to act. A typo there would send the problem to nobody.
func TestRuleSaysWhoActs(t *testing.T) {
	text := strings.Replace(good, "    severity: critical\n", "    severity: critical\n    who: platform\n", 1)
	rules, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	log := obs("log.snippet", "pod", "api-1", map[string]any{"lines": []any{"Vault is sealed"}})
	node := obs("node.condition", "node", "n1", map[string]any{"reason": "KubeletReady"})
	_, hs, _, _ := rules[0].Analyze(context.Background(), &analyze.AnalysisInput{Observations: []model.Observation{log, node}})
	if len(hs) != 1 || hs[0].Side != model.SidePlatform {
		t.Fatalf("%+v", hs)
	}
	if _, err := Parse([]byte(strings.Replace(text, "who: platform", "who: plattform", 1))); err == nil || !strings.Contains(err.Error(), "plattform") {
		t.Errorf("err = %v", err)
	}
}

// The message of an ended container can be the end of its log.
func TestLogTextIsMarked(t *testing.T) {
	rules, err := Parse([]byte(`rules:
  - id: license
    cause: The license ended
    when:
      - {kind: log.snippet, field: lines, contains: license}
      - {kind: container.terminated, field: message, contains: license}
      - {kind: container.terminated, field: reason, equals: Error}
`))
	if err != nil {
		t.Fatal(err)
	}
	_, hs, _, err := rules[0].Analyze(context.Background(), &analyze.AnalysisInput{Observations: []model.Observation{
		obs("log.snippet", "pod", "api-1", map[string]any{"lines": []any{"no license"}}),
		obs("container.terminated", "pod", "api-1", map[string]any{"reason": "Error", "message": "no license"})}})
	if err != nil || len(hs) != 1 {
		t.Fatal(hs, err)
	}
	for i, want := range []bool{true, true, false, false} {
		if l := hs[0].Score.Lines[i]; l.Log != want {
			t.Errorf("%q: marked %v", l.Label, l.Log)
		}
	}
}

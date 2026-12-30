package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// run executes the real command tree and returns stdout, stderr and the exit
// code the process would have.
func run(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	if os.Getenv("KUBETECTIVE_HOME") == "" {
		t.Setenv("KUBETECTIVE_HOME", t.TempDir())
	}
	var out, errOut bytes.Buffer
	root := newRoot()
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err := root.Execute()
	code := 0
	var ex *exitError
	switch {
	case errors.As(err, &ex):
		code = ex.code
	case err != nil:
		code = 1
		errOut.WriteString(err.Error())
	}
	return out.String(), errOut.String(), code
}

const (
	oomRecord     = "../../scenarios/oom-after-deploy/record.jsonl"
	healthyRecord = "../../scenarios/healthy/record.jsonl"
	unknownRecord = "../../scenarios/unexplained-not-ready/record.jsonl"
)

func TestExitCode(t *testing.T) {
	noCluster := filepath.Join(t.TempDir(), "no-such-kubeconfig")
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"off by default", []string{"replay", oomRecord}, 0},
		{"high verdict", []string{"replay", oomRecord, "--exit-code"}, 2},
		{"lower threshold", []string{"replay", oomRecord, "--exit-code=medium"}, 2},
		{"higher threshold", []string{"replay", oomRecord, "--exit-code=critical"}, 0},
		{"healthy", []string{"replay", healthyRecord, "--exit-code"}, 0},
		{"broken for an unknown reason", []string{"replay", unknownRecord, "--exit-code"}, 2},
		{"no record", []string{"replay", "nope", "--exit-code"}, 3},
		{"no record, no flag", []string{"replay", "nope"}, 1},
		{"no cluster", []string{"investigate", "pod/x", "--kubeconfig", noCluster, "--exit-code"}, 3},
		{"bad threshold", []string{"replay", oomRecord, "--exit-code=loud"}, 1},
		{"bad format", []string{"replay", oomRecord, "--format=yaml"}, 1},
	} {
		if _, stderr, got := run(t, tc.args...); got != tc.want {
			t.Errorf("%s: exit code %d, want %d (%s)", tc.name, got, tc.want, stderr)
		}
	}
}

func TestReplayFormats(t *testing.T) {
	out, _, _ := run(t, "replay", oomRecord, "--format=markdown")
	for _, want := range []string{"ROOT CAUSE", "EVIDENCE", "RECOMMENDATION", "`deployment/prod/checkout`"} {
		if !strings.Contains(out, want) {
			t.Errorf("markdown lacks %q:\n%s", want, out)
		}
	}
	out, _, _ = run(t, "replay", unknownRecord)
	if !strings.Contains(out, "Unknown. Something is broken") {
		t.Errorf("text does not say unknown:\n%s", out)
	}
}

func TestDemo(t *testing.T) {
	home := t.TempDir()
	t.Setenv("KUBETECTIVE_HOME", home)
	t.Setenv("KUBECONFIG", filepath.Join(home, "none"))
	want := map[string]string{"commit": "memory limit of checkout: 256Mi to 32Mi", "config": "LOG_LEVEL", "upstream": "waits for service db"}
	for _, d := range demos {
		if out, _, code := run(t, "demo", d.name); code != 0 || !strings.Contains(out, want[d.name]) {
			t.Errorf("demo %s (exit %d) lacks %q:\n%s", d.name, code, want[d.name], out)
		}
	}
	short, notes, _ := run(t, "demo", "config")
	if strings.Contains(short, "TIMELINE") || !strings.Contains(short, "WHO ACTS: workload owner") || !strings.Contains(notes, "demo config --details") {
		t.Errorf("demo is not short, or does not mention --details:\n%s%s", short, notes)
	}
	if long, _, _ := run(t, "demo", "config", "--details"); !strings.Contains(long, "TIMELINE") {
		t.Errorf("demo --details:\n%s", long)
	}
	out, _, _ := run(t, "demo", "--format=json")
	if !json.Valid([]byte(out)) {
		t.Error("demo --format=json is not valid JSON")
	}
	if _, _, code := run(t, "demo", "nope"); code == 0 {
		t.Error("unknown demo accepted")
	}
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Errorf("demo wrote %v", left)
	}
}

func TestResolve(t *testing.T) {
	home := t.TempDir()
	t.Setenv("KUBETECTIVE_HOME", home)
	dir := filepath.Join(home, "incidents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(oomRecord)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "incident-1-x.jsonl"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := run(t, "incidents", "resolve", "incident-1-x", "raised", "the", "limit"); code != 0 {
		t.Fatal(stderr)
	}
	b, _ = os.ReadFile(filepath.Join(dir, "incident-1-x.jsonl"))
	if !strings.Contains(string(b), `"note":"raised the limit"`) {
		t.Error("the note was not written")
	}
	if _, _, code := run(t, "incidents", "resolve", "incident-404", "x"); code != 1 {
		t.Error("an unknown incident was resolved")
	}
}

// `kubectl investigate scan` must run the scan, not look for a pod named scan.
func TestEveryCommandIsKnownToThePlugin(t *testing.T) {
	root := newRoot()
	for _, c := range root.Commands() {
		if !isKnownCommand(root, c.Name()) {
			t.Errorf("%s would be taken for a pod", c.Name())
		}
	}
	if isKnownCommand(root, "pod/web") {
		t.Error("a target was taken for a command")
	}
}

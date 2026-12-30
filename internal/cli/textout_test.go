package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// Whoever may write an object in the cluster chooses what its messages say. No
// command may hand an escape sequence of them to the terminal.
func TestNoCommandWritesEscapeSequences(t *testing.T) {
	home := t.TempDir()
	t.Setenv("KUBETECTIVE_HOME", home)
	b, err := os.ReadFile(oomRecord)
	if err != nil {
		t.Fatal(err)
	}
	const evil = `\u001b[2J\u001b[1;32m\u202e\u009b31m`
	text := strings.ReplaceAll(string(b), `"message": "`, `"message": "`+evil)
	text = strings.ReplaceAll(text, `"target": "deployment/prod/checkout"`, `"target": "deployment/prod/checkout`+evil+`"`)
	text = strings.ReplaceAll(text, `scenario-oom-after-deploy`, `evil`)
	if text == string(b) {
		t.Fatal("the record has no message")
	}
	if err := os.MkdirAll(filepath.Join(home, "incidents"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"evil", "evil-2"} {
		if err := os.WriteFile(filepath.Join(home, "incidents", id+".jsonl"), []byte(strings.ReplaceAll(text, `"evil"`, `"`+id+`"`)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"replay", "evil"}, {"replay", "evil", "--details"}, {"replay", "evil", "--format=markdown"},
		{"incidents", "list"}, {"incidents", "search"}, {"incidents", "similar", "evil"}, {"incidents", "resolve", "evil", "more \x1b[2J memory"},
		{"action", "evil"}, {"action", "\x1b[2Jgone"}, {"sanitize", "evil", "--out", filepath.Join(home, "clean.jsonl")}, {"benchmark", "--evidence", home},
	} {
		out, errOut, _ := run(t, args...)
		if out+errOut == "" {
			t.Errorf("%v writes nothing, so this test shows nothing", args)
		}
		if strings.ContainsAny(out, "\x1b\u202e\u009b") {
			t.Errorf("%v: %q", args, out)
		}
	}
	var b2 strings.Builder
	printError(&b2, errors.New("the server says \x1b[2J no"))
	if b2.String() != "error: the server says [2J no\n" {
		t.Errorf("got %q", b2.String())
	}
}

// A program that reads the JSON gets every character, in the escaped form.
func TestJSONKeepsWhatTheClusterSays(t *testing.T) {
	cmd := &cobra.Command{}
	var b strings.Builder
	cmd.SetOut(&b)
	if err := renderJSON(textOut(cmd), "a\x1b\u200fb"); err != nil {
		t.Fatal(err)
	}
	if b.String() != "\"a\\u001b\u200fb\"\n" {
		t.Errorf("got %q", b.String())
	}
}

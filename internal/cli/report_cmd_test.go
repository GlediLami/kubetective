package cli

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

func runReport(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newReportCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

func TestReportHidesNamesAndFillsTheIssue(t *testing.T) {
	src, err := os.ReadFile("../../scenarios/config-regression/record.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "incident-1-checkout.jsonl")
	if err := os.WriteFile(in, src, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "out.jsonl.txt")
	out, err := runReport(t, in, "--out", dest, "--cause", "disk full & 100% used #1")
	if err != nil {
		t.Fatal(err, out)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	link := regexp.MustCompile(`https://\S+`).FindString(out)
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	body := u.Query().Get("body")
	for _, name := range []string{"checkout", "node-a", "9f2c1a7d", "eng@example.com", "PlatformEng", "registry.example"} {
		if strings.Contains(string(got), name) {
			t.Errorf("the file still holds %q", name)
		}
		if strings.Contains(body, name) || strings.Contains(u.Query().Get("title"), name) {
			t.Errorf("the issue holds %q", name)
		}
	}
	if !strings.Contains(body, "disk full & 100% used #1") || !strings.Contains(body, "config-regression") || u.Host != "github.com" {
		t.Errorf("link: %s", link)
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".kubetective-report-*"))
	if len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	if fi, _ := os.Stat(dest); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	if same, _ := os.ReadFile(in); !bytes.Equal(same, src) {
		t.Error("the original changed")
	}
	if _, err := runReport(t, in, "--out", dest); err == nil {
		t.Error("overwrote a file without --force")
	}
	if _, err := runReport(t, in, "--out", dest, "--force", "--cause", strings.Repeat("x", maxCause+1)); err == nil {
		t.Error("took a cause that is too long")
	}
}

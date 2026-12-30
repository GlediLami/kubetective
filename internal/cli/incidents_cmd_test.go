package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/record"
)

// storeWith fills a store from scenarios: age of the record to scenario name.
func storeWith(t *testing.T, days map[int]string) (string, map[int]string) {
	t.Helper()
	dir, ids := t.TempDir(), map[int]string{}
	t.Setenv("KUBETECTIVE_INCIDENTS_DIR", dir)
	for age, name := range days {
		b, err := os.ReadFile(filepath.Join("../../scenarios", name, "record.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		ids[age] = fmt.Sprintf("incident-%d-x", time.Now().Add(-time.Duration(age)*24*time.Hour).Unix())
		if err := os.WriteFile(filepath.Join(dir, ids[age]+".jsonl"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "record.jsonl"), nil, 0o600); err != nil { // not ours
		t.Fatal(err)
	}
	return dir, ids
}

func incidents(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newIncidentsCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func left(t *testing.T) int {
	t.Helper()
	ids, err := record.NewDefaultStore().List()
	if err != nil {
		t.Fatal(err)
	}
	return len(ids)
}

func TestIncidentsPrune(t *testing.T) {
	const s = "oom-after-deploy"
	dir, ids := storeWith(t, map[int]string{1: s, 10: s, 40: s, 50: s})
	out, err := incidents(t, "prune", "--older-than", "30d")
	if err != nil || strings.Count(out, "would remove") != 2 || !strings.Contains(out, "Nothing was removed") || left(t) != 5 {
		t.Fatalf("dry run: %v, %d left\n%s", err, left(t), out)
	}
	if out, err = incidents(t, "prune", "--dry-run", "--keep", "1"); err != nil || strings.Count(out, "would remove") != 3 || left(t) != 5 {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if out, err = incidents(t, "prune", "--older-than", "30d", "--yes"); err != nil || !strings.Contains(out, "2 record(s) removed") || left(t) != 3 {
		t.Fatalf("%v, %d left\n%s", err, left(t), out)
	}
	if out, err = incidents(t, "prune", "--keep", "1", "--yes"); err != nil || left(t) != 2 {
		t.Fatalf("%v, %d left\n%s", err, left(t), out)
	}
	for _, name := range []string{ids[1], "record"} {
		if _, err := os.Stat(filepath.Join(dir, name+".jsonl")); err != nil {
			t.Error(err)
		}
	}
	if out, err = incidents(t, "prune", "--keep", "1", "--yes"); err != nil || !strings.Contains(out, "nothing to remove") {
		t.Errorf("%v %s", err, out)
	}
	for _, args := range [][]string{{}, {"--keep", "1", "--older-than", "1d"}, {"--keep", "-1"}, {"--older-than", "0d"}, {"--older-than", "-3h"}, {"--older-than", "99999999999d"}, {"--older-than", "30501w"}, {"--older-than", ""}, {"--older-than", "soon"}, {"--keep", "0", "--dry-run", "--yes"}} {
		if out, err := incidents(t, append([]string{"prune"}, args...)...); err == nil {
			t.Errorf("%v was accepted: %s", args, out)
		}
	}
	if left(t) != 2 {
		t.Errorf("%d left", left(t))
	}
	t.Setenv("KUBETECTIVE_INCIDENTS_DIR", filepath.Join(dir, "missing"))
	if _, err := incidents(t, "prune", "--keep", "1", "--yes"); err != nil {
		t.Errorf("no store yet: %v", err)
	}
}

func TestIncidentsRm(t *testing.T) {
	const s = "oom-after-deploy"
	dir, ids := storeWith(t, map[int]string{1: s, 2: s, 3: s})
	outside := filepath.Join(filepath.Dir(dir), "outside.jsonl")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"../outside", outside, "", "nope", ".."} {
		if out, err := incidents(t, "rm", ids[1], id, "--yes"); err == nil {
			t.Errorf("%q was accepted: %s", id, out)
		}
	}
	if out, err := incidents(t, "rm", ids[1]); err != nil || !strings.Contains(out, "Nothing was removed") || left(t) != 4 {
		t.Fatalf("%v, %d left\n%s", err, left(t), out)
	}
	if out, err := incidents(t, "rm", ids[1], ids[1], "--yes"); err != nil || !strings.Contains(out, "1 record(s) removed") || left(t) != 3 {
		t.Fatalf("%v, %d left\n%s", err, left(t), out)
	}
	if _, err := incidents(t, "similar", ids[2]); err != nil {
		t.Error(err)
	}
}

func TestIncidentFilter(t *testing.T) {
	_, ids := storeWith(t, map[int]string{1: "oom-after-deploy", 2: "live-rbac-denied"})
	store := record.NewDefaultStore()
	all, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		f    incidentFilter
		want string
	}{
		{incidentFilter{status: "crashloopbackoff"}, ids[2]},
		{incidentFilter{status: "OOMKILLED"}, ids[1]},
		{incidentFilter{status: "crashloop"}, ""}, // exact values only
		{incidentFilter{cluster: "nope"}, ""},
	} {
		got, err := c.f.apply(t.Context(), store, all)
		if err != nil || strings.Join(got, ",") != c.want {
			t.Errorf("%+v = %v, %v", c.f, got, err)
		}
	}
	if _, err := (&incidentFilter{severity: "bad"}).apply(t.Context(), store, all); err == nil {
		t.Error("an unknown severity was accepted")
	}
}

func TestBenchmarkFilter(t *testing.T) {
	run := func(args ...string) (string, error) {
		cmd := newBenchmarkCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"../../scenarios"}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run("--filter", "oom-after-deploy", "--verbose")
	if err != nil || strings.Count(out, " [") != 1 || !strings.Contains(out, "OOMKILLED") || !strings.Contains(out, "+") {
		t.Errorf("%v\n%s", err, out)
	}
	if out, err = run("--filter", "live-gpu*", "--verbose"); err != nil || strings.Count(out, "live-gpu") < 4 || strings.Contains(out, "oom-after-deploy") {
		t.Errorf("%v\n%s", err, out)
	}
	for _, args := range [][]string{{"--filter", "nothing-like-this"}, {"--filter", "[a"}, {"--filter", "oom", "--adopt"}} {
		if _, err := run(args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

func TestServerGuard(t *testing.T) {
	t.Setenv("KUBETECTIVE_SERVER_TOKEN", "env")
	for _, c := range []struct {
		flag   string
		noAuth bool
		want   string
	}{{"", false, "env"}, {"flag", false, "flag"}, {"", true, ""}} {
		if g, err := serverGuard(c.flag, c.flag != "", c.noAuth, 1); err != nil || g.Token != c.want {
			t.Errorf("%+v: %v %v", c, g.Token, err)
		}
	}
	if _, err := serverGuard("", false, false, -1); err == nil {
		t.Error("a negative limit was accepted")
	}
	if _, err := serverGuard("", true, false, 1); err == nil {
		t.Error("an empty --auth-token opened the server")
	}
	t.Setenv("KUBETECTIVE_SERVER_TOKEN", "  ")
	if _, err := serverGuard("", false, false, 1); err == nil {
		t.Error("a blank variable opened the server")
	}
	for addr, want := range map[string]bool{":8080": false, "0.0.0.0:80": false, "127.0.0.1:8080": true, "[::1]:80": true, "localhost:1": true, "10.0.0.1:80": false} {
		if loopback(addr) != want {
			t.Errorf("%s", addr)
		}
	}
}

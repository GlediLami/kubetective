package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/record"
)

// countingAPI is a small cluster that remembers what it was asked.
type countingAPI struct {
	url string
	uid string // of the namespace kube-system, empty when it may not be read
	mu  sync.Mutex
	log []string
}

func newCountingAPI(t *testing.T, w workload) *countingAPI {
	t.Helper()
	a := &countingAPI{}
	h := apiHandler(w)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.log = append(a.log, r.Method+" "+r.URL.Path)
		uid := a.uid
		a.mu.Unlock()
		if r.URL.Path == "/api/v1/namespaces/kube-system" {
			if uid == "" {
				http.Error(rw, "forbidden", http.StatusForbidden)
				return
			}
			rw.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(rw, `{"kind":"Namespace","apiVersion":"v1","metadata":{"name":"kube-system","uid":%q}}`, uid)
			return
		}
		h.ServeHTTP(rw, r)
	}))
	t.Cleanup(srv.Close)
	a.url, a.uid = srv.URL, "uid-of-"+srv.URL
	return a
}

func (a *countingAPI) setUID(uid string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.uid = uid
}

// take returns the requests since the last call.
func (a *countingAPI) take() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	log := a.log
	a.log = nil
	return log
}

func writes(log []string) (out []string) {
	for _, l := range log {
		if !strings.HasPrefix(l, "GET ") {
			out = append(out, l)
		}
	}
	return out
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// twoClusters writes a kubeconfig whose current context is prod.
func twoClusters(t *testing.T) (prod, staging *countingAPI, kubeconfig string) {
	t.Helper()
	isolateAlertEnv(t)
	prod, staging = newCountingAPI(t, brokenImage("checkout")), newCountingAPI(t, brokenImage("checkout"))
	kubeconfig = filepath.Join(t.TempDir(), "kubeconfig")
	writeFile(t, kubeconfig, fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: p, cluster: {server: %q}}, {name: s, cluster: {server: %q}}]
contexts: [{name: prod, context: {cluster: p, namespace: prod}}, {name: staging, context: {cluster: s, namespace: prod}}]
current-context: prod
`, prod.url, staging.url))
	t.Setenv("KUBECONFIG", kubeconfig)
	useSettings(t, "")
	return prod, staging, kubeconfig
}

// useSettings loads kubetective.yaml like the start of the program does.
func useSettings(t *testing.T, yaml string) {
	t.Helper()
	writeFile(t, config.SettingsPath(), yaml)
	old := currentSettings
	t.Cleanup(func() { currentSettings = old })
	var err error
	if currentSettings, err = config.LoadSettings(); err != nil {
		t.Fatal(err)
	}
}

const brokenPod = "pod/prod/checkout-abc12-x1"

var recordRE = regexp.MustCompile(`record: \S*?(incident-[^ /\\]+)\.jsonl`)

// recordIncident investigates the broken pod and returns the incident and the
// action that restarts it.
func recordIncident(t *testing.T, args ...string) (id, act string) {
	t.Helper()
	out, stderr, code := run(t, append([]string{"investigate", brokenPod}, args...)...)
	m := recordRE.FindStringSubmatch(out)
	if code != 0 || m == nil {
		t.Fatalf("investigate: %s%s", out, stderr)
	}
	out, stderr, _ = run(t, append([]string{"action", m[1]}, args...)...)
	act = regexp.MustCompile(`act-\w+`).FindString(out)
	if act == "" {
		t.Fatalf("no action: %s%s", out, stderr)
	}
	return m[1], act
}

// serveOnce runs the real server, sends one request and stops it.
func serveOnce(t *testing.T, path, body string, header http.Header, args ...string) error {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	root := newRoot()
	root.SetArgs(append([]string{"serve", "--listen", addr}, args...))
	go func() { done <- root.ExecuteContext(ctx) }()
	defer func() { stop(); <-done }()
	for try := 0; try < 100; try++ {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+path, strings.NewReader(body))
		req.Header = header.Clone()
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			select {
			case err := <-done:
				done <- err
				return err
			case <-time.After(20 * time.Millisecond):
			}
			continue
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("status %s", resp.Status)
		}
		return nil
	}
	return fmt.Errorf("the server did not start")
}

// Every command that connects, by every way to choose the cluster. Exactly the
// chosen cluster may be asked.
func TestEveryCommandAsksTheChosenCluster(t *testing.T) {
	alertFile := filepath.Join(t.TempDir(), "alert.json")
	writeFile(t, alertFile, alertmanagerBody("HighLatency", "checkout"))
	runs := func(args ...string) func(*testing.T, ...string) error {
		return func(t *testing.T, flags ...string) error {
			_, stderr, code := run(t, append(args, flags...)...)
			if code != 0 {
				return fmt.Errorf("exit %d: %s", code, stderr)
			}
			return nil
		}
	}
	commands := map[string]func(*testing.T, ...string) error{
		"investigate": runs("investigate", "deployment/checkout"), // the namespace comes from the context
		"scan":        runs("scan"),
		"doctor":      runs("doctor"),
		"alert":       runs("alert", "alertmanager", "--file", alertFile),
		"serve": func(t *testing.T, flags ...string) error {
			return serveOnce(t, "/v1/investigate", `{"target":"deployment/checkout"}`, http.Header{}, flags...)
		},
		"mcp": func(t *testing.T, flags ...string) error {
			kubeCtx := ""
			if len(flags) == 2 {
				kubeCtx = flags[1]
			}
			out, err := newMCPServer("", kubeCtx).HandleMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"investigate","arguments":{"target":"deployment/checkout"}}}`))
			if err == nil && !strings.Contains(string(out), "Image pull failure") {
				err = fmt.Errorf("answer: %s", out)
			}
			return err
		},
	}
	ways := []struct {
		name, env, settings string
		flags               []string
		staging             bool
	}{
		{"flag beats the rest", "prod", "context: prod\n", []string{"--context", "staging"}, true},
		{"variable beats the file", "staging", "context: prod\n", nil, true},
		{"file beats the current context", "", "context: staging\n", nil, true},
		{"current context", "", "", nil, false},
	}
	for name, command := range commands {
		for _, way := range ways {
			t.Run(name+"/"+way.name, func(t *testing.T) {
				prod, staging, _ := twoClusters(t)
				t.Setenv("KUBETECTIVE_CONTEXT", way.env)
				useSettings(t, way.settings)
				if err := command(t, way.flags...); err != nil {
					t.Fatal(err)
				}
				chosen, other := prod, staging
				if way.staging {
					chosen, other = staging, prod
				}
				if len(chosen.take()) == 0 {
					t.Error("the chosen cluster was not asked")
				}
				if got := other.take(); len(got) != 0 {
					t.Errorf("the other cluster was asked: %v", got)
				}
			})
		}
		t.Run(name+"/unknown context", func(t *testing.T) {
			prod, staging, _ := twoClusters(t)
			t.Setenv("KUBETECTIVE_CONTEXT", "stagign")
			err := command(t)
			if err == nil || name != "doctor" && !strings.Contains(err.Error(), "stagign") {
				t.Errorf("error = %v", err)
			}
			if got := append(prod.take(), staging.take()...); len(got) != 0 {
				t.Errorf("a cluster was asked: %v", got)
			}
		})
	}
}

// The alert webhook of serve has a pipeline of its own.
func TestServedAlertsAskTheChosenCluster(t *testing.T) {
	prod, staging, _ := twoClusters(t)
	t.Setenv("KUBETECTIVE_CONTEXT", "staging")
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	t.Setenv("KUBETECTIVE_ALERT_TOKEN", "t")
	a, err := alertEndpoint(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := parseAlertPayload("alertmanager", func() string {
		f := filepath.Join(t.TempDir(), "a.json")
		writeFile(t, f, alertmanagerBody("HighLatency", "checkout"))
		return f
	}())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Handle(ctx, p); err != nil {
		t.Fatal(err)
	}
	if len(staging.take()) == 0 || len(prod.take()) != 0 {
		t.Error("the alert was investigated on the wrong cluster")
	}
}

func TestActionChangesOnlyTheChosenCluster(t *testing.T) {
	for _, way := range []struct {
		name, env, settings string
		flags               []string
	}{
		{"flag", "prod", "context: prod\n", []string{"--context", "staging"}},
		{"variable", "staging", "context: prod\n", nil},
		{"file", "", "context: staging\n", nil},
	} {
		t.Run(way.name, func(t *testing.T) {
			prod, staging, kubeconfig := twoClusters(t)
			t.Setenv("KUBETECTIVE_CONTEXT", way.env)
			useSettings(t, way.settings)
			id, act := recordIncident(t, way.flags...)

			staging.take()
			out, _, _ := run(t, append([]string{"action", id}, way.flags...)...)
			t.Logf("preview:\n%s", strings.ReplaceAll(out, kubeconfig, "KUBECONFIG"))
			if !strings.Contains(out, "(context staging)") || !strings.Contains(out, "--dry-run=client --context staging") {
				t.Error("the preview does not name the cluster")
			}
			if got := staging.take(); len(got) != 0 {
				t.Errorf("the preview asked the cluster: %v", got)
			}

			out, stderr, code := run(t, append([]string{"action", id, "--apply", act, "--yes"}, way.flags...)...)
			t.Logf("apply:\n%s%s", out, stderr)
			if code != 0 || !strings.Contains(out, "(context staging)") || strings.Contains(stderr, "note:") {
				t.Errorf("exit %d", code)
			}
			if got := writes(staging.take()); len(got) != 1 || !strings.HasPrefix(got[0], "DELETE ") {
				t.Errorf("staging was asked to write %v", got)
			}
			if got := prod.take(); len(got) != 0 {
				t.Errorf("prod was asked: %v", got)
			}
		})
	}
}

func TestActionRefusesAnotherCluster(t *testing.T) {
	prod, staging, _ := twoClusters(t)
	id, act := recordIncident(t, "--context", "staging")
	staging.take()

	out, _, _ := run(t, "action", id)
	t.Logf("preview:\n%s", out)
	if !strings.Contains(out, "WARNING: --apply will refuse") {
		t.Error("the preview does not warn")
	}
	_, stderr, code := run(t, "action", id, "--apply", act, "--yes")
	t.Logf("apply: %s", stderr)
	if code == 0 || !strings.Contains(stderr, "nothing was changed") || !strings.Contains(stderr, "(context prod)") {
		t.Errorf("exit %d", code)
	}
	if _, stderr, code := run(t, "action", id, "--apply", act, "--yes", "--context", "nope"); code == 0 || !strings.Contains(stderr, `context "nope" is not in the kubeconfig (it has prod, staging)`) {
		t.Errorf("unknown context: exit %d, %s", code, stderr)
	}
	if got := append(prod.take(), staging.take()...); len(got) != 0 {
		t.Errorf("a cluster was asked: %v", got)
	}
}

// Without an id, or with one that the user set, the clusters cannot be
// compared. Both work, and say so.
func TestActionNotesWhatItCannotCompare(t *testing.T) {
	t.Run("old record", func(t *testing.T) {
		prod, _, _ := twoClusters(t)
		id, act := recordIncident(t)
		path := filepath.Join(config.DefaultDir(), "incidents", id+".jsonl")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		old := regexp.MustCompile(`"cluster_u?id":"[^"]*",?`).ReplaceAllString(string(b), "")
		if old == string(b) {
			t.Fatal("the record had no id")
		}
		writeFile(t, path, old)
		out, stderr, code := run(t, "action", id, "--apply", act, "--yes")
		if code != 0 || !strings.Contains(stderr, "note: this incident does not say on which cluster") || !strings.Contains(stderr, "(context prod)") || len(writes(prod.take())) != 1 {
			t.Errorf("exit %d: %s%s", code, out, stderr)
		}
	})
	t.Run("own id", func(t *testing.T) {
		prod, _, _ := twoClusters(t)
		uid := prod.uid
		prod.setUID("")
		t.Setenv("KUBETECTIVE_CLUSTER_ID", "shop")
		id, act := recordIncident(t)
		out, stderr, code := run(t, "action", id, "--apply", act, "--yes")
		if code != 0 || !strings.Contains(stderr, "one that you set") || !strings.Contains(out, "cluster: shop (context prod)") {
			t.Errorf("exit %d: %s%s", code, out, stderr)
		}
		// With the UID there is nothing left to say.
		prod.setUID(uid)
		id, act = recordIncident(t)
		if _, stderr, code := run(t, "action", id, "--apply", act, "--yes"); code != 0 || strings.Contains(stderr, "note:") {
			t.Errorf("exit %d: %s", code, stderr)
		}
		// A record with the derived id stays usable after an id was set.
		t.Setenv("KUBETECTIVE_CLUSTER_ID", "")
		id, act = recordIncident(t)
		t.Setenv("KUBETECTIVE_CLUSTER_ID", "shop")
		if _, stderr, code := run(t, "action", id, "--apply", act, "--yes"); code != 0 || strings.Contains(stderr, "note:") {
			t.Errorf("exit %d: %s", code, stderr)
		}
	})
}

// Two clusters can have the same address, or the same id that the user set. The
// UID tells them apart.
func TestActionComparesTheUID(t *testing.T) {
	for _, own := range []string{"", "shop"} {
		for name, c := range map[string]struct {
			before, after string
			refused, note bool
		}{
			"same cluster":            {"a", "a", false, false},
			"another cluster":         {"a", "b", true, false},
			"record without a UID":    {"", "b", false, true},
			"account may not read it": {"a", "", false, true},
		} {
			t.Run(name+" "+own, func(t *testing.T) {
				prod, _, _ := twoClusters(t)
				t.Setenv("KUBETECTIVE_CLUSTER_ID", own)
				prod.setUID(c.before)
				id, act := recordIncident(t)
				prod.setUID(c.after)
				prod.take()

				out, _, _ := run(t, "action", id)
				if got := prod.take(); len(got) != 0 {
					t.Errorf("the preview asked the cluster: %v", got)
				}
				if known := c.before != ""; strings.Contains(out, "will ask this cluster for its UID") != known || strings.Contains(out, "note:") == known {
					t.Errorf("preview: %s", out)
				}

				_, stderr, code := run(t, "action", id, "--apply", act, "--yes")
				if refused := code != 0; refused != c.refused || refused != (len(writes(prod.take())) == 0) {
					t.Errorf("exit %d: %s", code, stderr)
				}
				if c.refused && (!strings.Contains(stderr, "kube-system namespaces differ") || !strings.Contains(stderr, "nothing was changed")) {
					t.Errorf("error %s", stderr)
				}
				if strings.Contains(stderr, "note:") != c.note {
					t.Errorf("note: %s", stderr)
				}
			})
		}
	}
}

// Only the record on this machine holds the UID.
func TestTheUIDStaysInTheRecord(t *testing.T) {
	prod, _, _ := twoClusters(t)
	prod.setUID("0a1b-uid")
	out, _, _ := run(t, "investigate", brokenPod, "--format", "json")
	if out == "" || strings.Contains(out, "0a1b-uid") {
		t.Errorf("output: %s", out)
	}
	id, _ := recordIncident(t)
	path := filepath.Join(config.DefaultDir(), "incidents", id+".jsonl")
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), `"cluster_uid":"0a1b-uid"`) {
		t.Error("the record has no UID")
	}
	inc, err := record.NewDefaultStore().Load(id)
	if err != nil || inc.Meta.ClusterUID != "0a1b-uid" {
		t.Fatalf("%+v, %v", inc, err)
	}
	if b, _ := json.Marshal(inc); strings.Contains(string(b), "0a1b-uid") {
		t.Error("the REST API and MCP return the UID")
	}
	for _, cmd := range []string{"sanitize", "report"} {
		dest := filepath.Join(t.TempDir(), "out.jsonl")
		out, stderr, code := run(t, cmd, id, "--out", dest)
		b, err := os.ReadFile(dest)
		if code != 0 || err != nil || strings.Contains(out+stderr+string(b), "0a1b-uid") {
			t.Errorf("%s: exit %d, %v\n%s%s\n%s", cmd, code, err, out, stderr, b)
		}
	}
}

// The console and the alert endpoint write records too.
func TestServedRecordsHoldTheUID(t *testing.T) {
	prod, _, _ := twoClusters(t)
	prod.setUID("0a1b-uid")
	if err := serveOnce(t, "/v1/investigate", `{"target":"`+brokenPod+`"}`, http.Header{}); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(config.DefaultDir(), "incidents", "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("records: %v", files)
	}
	if b, _ := os.ReadFile(files[0]); !strings.Contains(string(b), "0a1b-uid") {
		t.Error("the record has no UID")
	}
}

func TestChooseCluster(t *testing.T) {
	_, _, kubeconfig := twoClusters(t)
	useSettings(t, "namespace: top\nclusters:\n  prod: {namespace: shop, cluster_id: prod-eu}\n")
	c, err := chooseCluster("", "")
	if err != nil || c.context != "prod" || c.settings.Namespace != "shop" || c.name() != "prod-eu" {
		t.Errorf("the current context selects its profile: %+v, %v", c, err)
	}
	if c, err = chooseCluster("", "staging"); err != nil || c.settings.Namespace != "top" || c.name() != "staging" {
		t.Errorf("staging: %+v, %v", c, err)
	}

	// The kubeconfig follows the same order, and ~ works in the settings.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // the same on Windows
	other := filepath.Join(home, "other")
	writeFile(t, other, `{"contexts":[{"name":"o","context":{"cluster":"o"}}],"clusters":[{"name":"o","cluster":{"server":"http://127.0.0.1:1"}}],"current-context":"o"}`)
	useSettings(t, "kubeconfig: ~/other\n")
	if c, err = chooseCluster("", ""); err != nil || c.context != "prod" {
		t.Errorf("KUBECONFIG beats the file: %+v, %v", c, err)
	}
	t.Setenv("KUBECONFIG", kubeconfig+string(os.PathListSeparator)+other)
	if c, err = chooseCluster("", "o"); err != nil || c.context != "o" {
		t.Errorf("a list in KUBECONFIG: %+v, %v", c, err)
	}
	t.Setenv("KUBECONFIG", "")
	if c, err = chooseCluster("", ""); err != nil || c.context != "o" {
		t.Errorf("kubeconfig of the settings: %+v, %v", c, err)
	}
	if c, err = chooseCluster(kubeconfig, ""); err != nil || c.context != "prod" {
		t.Errorf("--kubeconfig beats all: %+v, %v", c, err)
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{"arn:aws:eks:eu-west-1:1:cluster/x": "arn:aws:eks:eu-west-1:1:cluster/x", "a b; rm x": "'a b; rm x'", "it's": `'it'\''s'`} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s", in, got)
		}
	}
}

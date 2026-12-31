package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/pkg/api"
)

func consoleServer(t *testing.T, ids ...string) (*REST, *httptest.Server) {
	t.Helper()
	store := record.NewStore(t.TempDir())
	for _, id := range ids {
		if _, err := store.Save(&model.Incident{ID: id, Meta: model.IncidentMeta{Target: "deployment/prod/checkout"}}); err != nil {
			t.Fatal(err)
		}
	}
	s := &REST{Inv: &scriptedInvestigator{res: testResult()}, Store: store}
	s.Replay = func(context.Context, *model.Incident) (*api.InvestigationResult, error) { return testResult(), nil }
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return s, srv
}

func fetch(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func get(t *testing.T, u string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fetch(t, req)
}

func TestConsolePagesAndAssets(t *testing.T) {
	_, srv := consoleServer(t, "incident-1700000000-a")
	_, page := get(t, srv.URL+"/")
	for _, p := range []string{"/", "/scan", "/upgrade", "/incidents/incident-1700000000-a"} {
		resp, body := get(t, srv.URL+p)
		if resp.StatusCode != http.StatusOK || body != page {
			t.Errorf("%s: status %d, or not the console page", p, resp.StatusCode)
		}
		csp := resp.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "script-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "unsafe") {
			t.Errorf("%s: weak content security policy %q", p, csp)
		}
	}
	// Everything the page asks for must be in the binary, and nothing else.
	refs := regexp.MustCompile(`(?:src|href)="(/ui/[^"]+)"`).FindAllStringSubmatch(page, -1)
	if len(refs) < 4 {
		t.Fatalf("found only %d assets in the page", len(refs))
	}
	for _, m := range refs {
		if resp, body := get(t, srv.URL+m[1]); resp.StatusCode != http.StatusOK || body == "" {
			t.Errorf("asset %s: status %d", path.Base(m[1]), resp.StatusCode)
		}
	}
	if resp, _ := get(t, srv.URL+"/nope"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown path: status %d, want 404", resp.StatusCode)
	}
}

// Records carry text from outside. The console may only put it on the page as
// text, and it may not load anything from another host.
func TestConsoleSourceIsSafe(t *testing.T) {
	for _, name := range []string{"index.html", "app.js", "app.css"} {
		data, err := uiFiles.ReadFile("ui/" + name)
		if err != nil {
			t.Fatal(err)
		}
		src := string(data)
		for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "createContextualFragment"} {
			if strings.Contains(src, bad) {
				t.Errorf("%s uses %s", name, bad)
			}
		}
		for _, u := range regexp.MustCompile(`https?://[^"'\s)]+`).FindAllString(src, -1) {
			if u != "http://www.w3.org/2000/svg" {
				t.Errorf("%s points at another host: %s", name, u)
			}
		}
	}
}

func TestConsoleRows(t *testing.T) {
	s, srv := consoleServer(t, "incident-1700000000-a", "incident-1800000000-b", "incident-1750000000-c")
	replays := 0
	s.Replay = func(context.Context, *model.Incident) (*api.InvestigationResult, error) {
		replays++
		res := testResult()
		res.Who = &model.Who{Side: model.SideWorkload, Reason: "It passed its limit."}
		return res, nil
	}
	var out struct {
		Incidents []string
		Items     []IncidentRow
		Total     int
	}
	for range 2 {
		_, body := get(t, srv.URL+"/v1/incidents?view=summary")
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
	}
	if out.Total != 3 || len(out.Items) != 3 || out.Items[0].ID != "incident-1800000000-b" || out.Items[2].ID != "incident-1700000000-a" {
		t.Fatalf("want three rows, newest first, got %+v", out)
	}
	if r := out.Items[0]; r.Status != "OOMKILLED" || r.Severity != model.SevHigh || r.Target != "deployment/prod/checkout" || r.Created == nil || r.Who == nil || r.Who.Side != model.SideWorkload {
		t.Errorf("row = %+v", r)
	}
	if replays != 3 {
		t.Errorf("replayed %d times, want 3: the second request must come from the cache", replays)
	}
	// Noting a fix changes the record, so its row must be read again.
	if err := s.Store.Resolve("incident-1800000000-b", model.Resolution{Note: "rolled back"}); err != nil {
		t.Fatal(err)
	}
	_, body := get(t, srv.URL+"/v1/incidents?view=summary")
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Items[0].Resolved {
		t.Error("the row still says the incident has no fix")
	}
}

func TestConsoleReport(t *testing.T) {
	_, srv := consoleServer(t, "incident-1700000000-a")
	resp, body := get(t, srv.URL+"/v1/incidents/incident-1700000000-a/report")
	var out IncidentReport
	if err := json.Unmarshal([]byte(body), &out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d, %v", resp.StatusCode, err)
	}
	if out.ID != "incident-1700000000-a" || out.Result == nil || out.Result.Meta.RecordID != out.ID {
		t.Errorf("report = %+v", out)
	}
	for _, id := range []string{"missing", "../secret", "/etc/passwd"} {
		if resp, _ := get(t, srv.URL+"/v1/incidents/"+url.PathEscape(id)+"/report"); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%q: status %d, want 404", id, resp.StatusCode)
		}
	}
}

func TestConsoleScan(t *testing.T) {
	s, srv := consoleServer(t)
	post := func(contentType, body string) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/scan", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		resp, _ := fetch(t, req)
		return resp.StatusCode
	}
	if got := post("application/json", "{}"); got != http.StatusNotImplemented {
		t.Errorf("without a cluster: status %d, want 501", got)
	}
	var asked string
	s.Scan = func(_ context.Context, ns string) (any, error) {
		asked = ns
		return map[string]any{"items": []any{}}, nil
	}
	if got := post("application/json", `{"namespace":"prod"}`); got != http.StatusOK || asked != "prod" {
		t.Errorf("status %d, namespace %q", got, asked)
	}
	if got := post("text/plain", "{}"); got != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: status %d, want 415", got)
	}
	if got := post("application/json", "{"); got != http.StatusBadRequest {
		t.Errorf("broken body: status %d, want 400", got)
	}
}

// A page on another site must not be able to start work through the browser of
// somebody who has the console open.
func TestCrossSitePostsAreRefused(t *testing.T) {
	s, srv := consoleServer(t)
	s.Scan = func(context.Context, string) (any, error) { return nil, nil }
	s.UpgradeCheck = func(context.Context, UpgradeRequest) (any, error) { return nil, nil }
	for _, p := range []string{"/v1/investigate", "/v1/scan", "/v1/upgrade-check"} {
		for site, want := range map[string]int{"cross-site": http.StatusForbidden, "same-origin": http.StatusOK, "": http.StatusOK} {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+p, strings.NewReader(`{"target":"deployment/prod/checkout"}`))
			req.Header.Set("Content-Type", "application/json")
			if site != "" {
				req.Header.Set("Sec-Fetch-Site", site)
			}
			if resp, _ := fetch(t, req); resp.StatusCode != want {
				t.Errorf("%s from %q: status %d, want %d", p, site, resp.StatusCode, want)
			}
		}
	}
}

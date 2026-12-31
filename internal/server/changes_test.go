package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/changes"
)

func TestChangesOverREST(t *testing.T) {
	s, srv := consoleServer(t)
	post := func(contentType, body string) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/changes", strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		resp, text := fetch(t, req)
		return resp.StatusCode, text
	}
	if got, _ := post("application/json", "{}"); got != http.StatusNotImplemented {
		t.Errorf("without a cluster: status %d, want 501", got)
	}
	var asked changes.Options
	s.Changes = func(_ context.Context, opt changes.Options) (*changes.Result, error) {
		asked = opt
		return &changes.Result{Changes: []changes.Change{}, NotVisible: changes.NotVisible}, nil
	}
	at := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	if got, text := post("application/json", `{"namespace":"prod","since":"30m","around":"`+at.Format(time.RFC3339)+`","limit":5}`); got != http.StatusOK || asked.Namespace != "prod" || asked.Since != 30*time.Minute || asked.Limit != 5 || !asked.Around.Equal(at) {
		t.Errorf("status %d, %+v, %s", got, asked, text)
	}
	if got, text := post("application/json", `{"namespace":"prod","since":"6h"}`); got != http.StatusOK || asked.Since != 6*time.Hour || !strings.Contains(text, `"changes":[]`) && !strings.Contains(text, `"changes": []`) || !strings.Contains(text, "not_visible") {
		t.Errorf("status %d, %+v, %s", got, asked, text)
	}
	empty := s.Changes
	s.Changes = func(context.Context, changes.Options) (*changes.Result, error) {
		return &changes.Result{Changes: []changes.Change{{Object: "deployment/prod/web", By: "alice"}}}, nil
	}
	if _, text := post("application/json", "{}"); strings.Contains(text, "alice") || !strings.Contains(text, "deployment/prod/web") {
		t.Errorf("the name of a person leaves: %s", text)
	}
	s.Changes = empty
	for _, bad := range []string{`{`, `{"since":"yesterday"}`, `{"since":"-1h"}`, `{"around":"x"}`, `{"limit":100000}`, `{"page":"x"}`} {
		if got, _ := post("application/json", bad); got != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", bad, got)
		}
	}
	if got, _ := post("text/plain", "{}"); got != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain: status %d, want 415", got)
	}
	if resp, body := get(t, srv.URL+"/changes"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "/ui/app.js") {
		t.Errorf("the page: status %d", resp.StatusCode)
	}
	// The view must be reachable without a login, and the data not.
	h := guarded(t, &Guard{Token: "secret"})
	if w := request(h, "GET", "/changes", ""); w.Code != http.StatusOK {
		t.Errorf("page with a token set: status %d", w.Code)
	}
	if w := request(h, "POST", "/v1/changes", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("data without a token: status %d", w.Code)
	}
}

func TestChangesOverMCP(t *testing.T) {
	m := mcpTestServer(t)
	ask := func(args string) string {
		r := call(t, m, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"changes","arguments":`+args+`}}`)
		return r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	}
	if got := ask(`{}`); !strings.Contains(got, "needs a live cluster") {
		t.Errorf("without a cluster: %s", got)
	}
	var asked changes.Options
	m.Changes = func(_ context.Context, opt changes.Options) (*changes.Result, error) {
		asked = opt
		return &changes.Result{Changes: []changes.Change{{Object: "deployment/prod/web", By: "alice"}}, NotVisible: changes.NotVisible}, nil
	}
	if got := ask(`{}`); strings.Contains(got, "alice") || !strings.Contains(got, "deployment/prod/web") {
		t.Errorf("the name of a person leaves: %s", got)
	}
	if got := ask(`{"namespace":"prod","since":"6h","limit":7}`); !strings.Contains(got, "not_visible") || asked.Namespace != "prod" || asked.Since != 6*time.Hour || asked.Limit != 7 {
		t.Errorf("%s %+v", got, asked)
	}
	if got := ask(`{"since":"soon"}`); !strings.Contains(got, "invalid since") {
		t.Errorf("a wrong duration: %s", got)
	}
}

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/record"
)

func request(h http.Handler, method, path, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(`{"target":"deployment/checkout"}`))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func guarded(t *testing.T, g *Guard) http.Handler {
	t.Helper()
	return g.Wrap((&REST{Inv: &scriptedInvestigator{res: testResult()}, Store: record.NewStore(t.TempDir())}).Handler())
}

func TestGuardToken(t *testing.T) {
	h := guarded(t, &Guard{Token: "s3cret"})
	for _, c := range []struct {
		method, path, auth string
		want               int
	}{
		{"POST", "/v1/investigate", "", 401},
		{"POST", "/v1/investigate", "Bearer wrong", 401},
		{"POST", "/v1/investigate", "Bearer ", 401},
		{"POST", "/v1/investigate", "Basic s3cret", 401},
		{"POST", "/v1/investigate", "s3cret", 401},
		{"POST", "/v1/investigate", "Bearer s3cret", 200},
		{"POST", "/v1/investigate", "bearer s3cret", 200},
		{"POST", "/v1/scan", "", 401},
		{"POST", "/v1/upgrade-check", "", 401},
		{"GET", "/v1/incidents", "", 401},
		{"GET", "/v1/incidents", "Bearer s3cret", 200},
		{"GET", "/v1/server", "", 401},
		{"GET", "/metrics", "", 401},
		{"GET", "/debug/pprof/", "", 401},
		{"GET", "/openapi.json/../v1/incidents", "", 401},
		{"POST", "/", "", 401},
		{"GET", "/healthz", "", 200},
		{"GET", "/openapi.json", "", 200},
		{"GET", "/", "", 200},
		{"GET", "/ui/app.js", "", 200},
	} {
		w := request(h, c.method, c.path, c.auth)
		if w.Code != c.want {
			t.Errorf("%s %s with %q = %d, want %d", c.method, c.path, c.auth, w.Code, c.want)
		}
		if c.want == 401 && w.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s: no WWW-Authenticate", c.path)
		}
	}
	if w := request(guarded(t, &Guard{}), "POST", "/v1/investigate", ""); w.Code != 200 {
		t.Errorf("without a token = %d", w.Code)
	}
}

func TestGuardRate(t *testing.T) {
	at := time.Unix(1000, 0)
	h := guarded(t, &Guard{PerMinute: 2, now: func() time.Time { return at }})
	for i, want := range []int{200, 200, 429} {
		w := request(h, "POST", "/v1/investigate", "")
		if w.Code != want {
			t.Fatalf("request %d = %d, want %d", i+1, w.Code, want)
		}
		if want == 429 && w.Header().Get("Retry-After") != "30" {
			t.Errorf("Retry-After = %q", w.Header().Get("Retry-After"))
		}
	}
	if w := request(h, "GET", "/v1/incidents", ""); w.Code != 200 {
		t.Errorf("reading is not limited: %d", w.Code)
	}
	at = at.Add(30 * time.Second)
	if w := request(h, "POST", "/v1/investigate", ""); w.Code != 200 {
		t.Errorf("after the wait = %d", w.Code)
	}

	// Guessing a token is limited, whatever the method.
	h = guarded(t, &Guard{Token: "x", PerMinute: 1, now: func() time.Time { return at }})
	request(h, "GET", "/v1/incidents", "Bearer a")
	if w := request(h, "GET", "/v1/incidents", "Bearer b"); w.Code != 429 {
		t.Errorf("second guess = %d", w.Code)
	}
}

func TestGuardCountsGuessesApart(t *testing.T) {
	h := guarded(t, &Guard{Token: "x", PerMinute: 2})
	for i := 0; i < 5; i++ {
		request(h, "POST", "/v1/investigate", "Bearer wrong")
	}
	if w := request(h, "POST", "/v1/investigate", "Bearer x"); w.Code != 200 {
		t.Errorf("the right token after wrong ones from the same address = %d", w.Code)
	}
	a, b := httptest.NewRequest("GET", "/", nil), httptest.NewRequest("GET", "/", nil)
	a.RemoteAddr, b.RemoteAddr = "[2001:db8:1:2::1]:5", "[2001:db8:1:2:ffff::9]:6"
	if client(a) != client(b) {
		t.Errorf("%s and %s", client(a), client(b))
	}
}

func TestGuardForgetsOldClients(t *testing.T) {
	at := time.Unix(1000, 0)
	g := &Guard{PerMinute: 1, now: func() time.Time { return at }}
	for i := 0; i < maxClients; i++ {
		g.take(string(rune(i + 1)))
	}
	if g.take("new") != 0 || len(g.clients) != maxClients {
		t.Errorf("a full table: %d clients", len(g.clients))
	}
	at = at.Add(2 * time.Minute)
	if g.take("newer") != 0 || len(g.clients) != 1 {
		t.Errorf("%d clients left", len(g.clients))
	}
}

func TestOpenAPIServed(t *testing.T) {
	w := request(guarded(t, &Guard{}), "GET", "/openapi.json", "")
	var doc struct {
		OpenAPI string                    `json:"openapi"`
		Paths   map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || !strings.HasPrefix(doc.OpenAPI, "3.") {
		t.Fatalf("%v %q", err, doc.OpenAPI)
	}
	for path, method := range map[string]string{
		"/v1/investigate": "post", "/v1/scan": "post", "/v1/upgrade-check": "post", "/v1/incidents": "get", "/v1/incidents/{id}": "get",
		"/v1/incidents/{id}/report": "get", "/v1/server": "get", "/healthz": "get", "/openapi.json": "get",
	} {
		if doc.Paths[path][method] == nil {
			t.Errorf("%s %s is missing", method, path)
		}
	}
	if r, _ := doc.Paths["/v1/investigate"]["post"].(map[string]any)["responses"].(map[string]any); r["401"] == nil || r["429"] == nil {
		t.Errorf("responses of investigate: %v", r)
	}
}

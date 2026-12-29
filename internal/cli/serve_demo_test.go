package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/server"
)

// The demo console must show a cause for every sample, and must not offer what
// needs a cluster.
func TestDemoServer(t *testing.T) {
	now := time.Now()
	rest, err := demoServer(t.TempDir(), now)
	if err != nil {
		t.Fatal(err)
	}
	h := rest.Handler()
	call := func(path string, out any) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	var info struct{ Demo, Live bool }
	if call("/v1/server", &info); !info.Demo || info.Live {
		t.Errorf("server = %+v", info)
	}
	var list struct{ Items []server.IncidentRow }
	call("/v1/incidents?view=summary", &list)
	if len(list.Items) != len(demos) {
		t.Fatalf("%d incidents, want %d", len(list.Items), len(demos))
	}
	for _, r := range list.Items {
		if r.Error != "" || r.Cause == "" || r.Created == nil || r.Created.After(now) {
			t.Errorf("row = %+v", r)
		}
		var rep server.IncidentReport
		call("/v1/incidents/"+r.ID+"/report", &rep)
		for _, e := range rep.Result.Evidence {
			if len(e.Facts) == 0 {
				t.Errorf("%s: evidence %s leads to no fact", r.ID, e.ID)
			}
		}
	}
}

package cli

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/server"
)

// serve must not end before the alerts are answered that it said yes to.
func TestServeAnswersWaitingAlertsBeforeItStops(t *testing.T) {
	answered := 0
	a := &server.Alerts{Token: "t", Handle: func(context.Context, *alert.Payload) error {
		time.Sleep(20 * time.Millisecond)
		answered++
		return nil
	}}
	a.Start(context.Background())
	h := (&server.REST{Alerts: a}).Handler()
	for _, name := range []string{"a", "b", "c"} {
		r := httptest.NewRequest(http.MethodPost, "/v1/alerts/alertmanager", strings.NewReader(alertmanagerBody("HighLatency", name)))
		r.Header.Set("Authorization", "Bearer t")
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != http.StatusAccepted {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
	}
	if err := shutDown(&http.Server{}, a); err != nil || answered != 3 {
		t.Errorf("%d answered, %v", answered, err)
	}
	if err := shutDown(&http.Server{}, nil); err != nil {
		t.Errorf("without alerts: %v", err)
	}
}

// What serve could not do is in its log without any flag.
func TestServeLogsWarnings(t *testing.T) {
	old, stderr := slog.Default(), os.Stderr
	defer func() { slog.SetDefault(old); os.Stderr = stderr }()
	for args, want := range map[string]string{"serve --auth-token=": "level=WARN", "serve --auth-token= --log-format=json": `"level":"WARN"`, "version": ""} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stderr = w
		root := newRoot()
		root.SetArgs(strings.Fields(args))
		root.SetOut(&bytes.Buffer{})
		_ = root.Execute() // an empty token stops serve
		slog.Warn("x")
		w.Close()
		os.Stderr = stderr
		var got bytes.Buffer
		_, _ = got.ReadFrom(r)
		if (want == "") != (got.Len() == 0) || !strings.Contains(got.String(), want) {
			t.Errorf("%s: %q", args, got.String())
		}
	}
}

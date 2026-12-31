// Package server exposes KubeTective over HTTP (REST) and MCP (stdio) -
// v0.6 roadmap: "REST API + server mode, MCP server (thin wrapper)".
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/GlediLami/kubetective/docs"
	"github.com/GlediLami/kubetective/internal/changes"
	"github.com/GlediLami/kubetective/internal/engine"
	"github.com/GlediLami/kubetective/internal/logging"
	"github.com/GlediLami/kubetective/internal/memory"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/pkg/api"
)

// REST is the HTTP API: investigate on demand, list/read incident records.
// The handler is a thin adapter over the same in-process pipeline the CLI
// uses.
type REST struct {
	Inv   api.Investigator
	Store *record.Store
	// ClusterID tags records saved through this server (multi-cluster
	// memory scoping, v0.9). Empty means the environment default.
	ClusterID string
	// ClusterUID reads the UID that goes into the records. It can be nil.
	ClusterUID func(ctx context.Context) string
	// Alerts receives alert webhooks. Nil or without a secret, the endpoint
	// does not exist.
	Alerts *Alerts
	// Replay runs the current engine over a record. The console needs it.
	Replay func(ctx context.Context, inc *model.Incident) (*api.InvestigationResult, error)
	// Scan ranks what is broken in the cluster. Nil without a live cluster.
	Scan func(ctx context.Context, namespace string) (any, error)
	// UpgradeCheck says what a drain of the nodes runs into. Nil without a live cluster.
	UpgradeCheck func(ctx context.Context, req UpgradeRequest) (any, error)
	// Changes lists what changed. Nil without a live cluster.
	Changes func(ctx context.Context, opt changes.Options) (*changes.Result, error)
	// Demo marks a server that shows sample incidents and has no cluster.
	Demo bool

	cache rowCache
}

func (s *REST) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /openapi.json", handleOpenAPI)
	mux.HandleFunc("POST /v1/investigate", s.handleInvestigate)
	mux.HandleFunc("GET /v1/incidents", s.handleListIncidents)
	mux.HandleFunc("GET /v1/incidents/{id}", s.handleGetIncident)
	if s.Alerts.Enabled() {
		mux.Handle("POST /v1/alerts/{provider}", s.Alerts)
	}
	// Read-only web UI + self-telemetry (v0.8).
	mux.HandleFunc("GET /{$}", s.handleConsole)
	mux.HandleFunc("GET /scan", s.handleConsole)
	mux.HandleFunc("GET /upgrade", s.handleConsole)
	mux.HandleFunc("GET /changes", s.handleConsole)
	mux.HandleFunc("GET /incidents/{id}", s.handleConsole)
	mux.Handle("GET /ui/", consoleAssets())
	mux.HandleFunc("GET /v1/incidents/{id}/report", s.handleIncidentReport)
	mux.HandleFunc("POST /v1/scan", s.handleScan)
	mux.HandleFunc("POST /v1/upgrade-check", s.handleUpgradeCheck)
	mux.HandleFunc("POST /v1/changes", s.handleChanges)
	mux.HandleFunc("GET /v1/server", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"version": engine.Version, "cluster_id": s.ClusterID, "demo": s.Demo, "live": s.Scan != nil})
	})
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	// The login is optional, so a page on another site must not be able to make the
	// browser start work here. Clients that are not browsers are not affected.
	return withLogging(http.NewCrossOriginProtection().Handler(mux))
}

var openAPI = sync.OnceValues(func() ([]byte, error) { return yaml.YAMLToJSON(docs.OpenAPI) })

func handleOpenAPI(w http.ResponseWriter, _ *http.Request) {
	b, err := openAPI()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

// defaultWindow applies when a request names none. Without it an OOM kill from
// last month would count as current.
const defaultWindow = 30 * time.Minute

type investigateRequest struct {
	Target       string `json:"target"`
	Namespace    string `json:"namespace,omitempty"`
	SinceMinutes int    `json:"since_minutes,omitempty"` // 0 = default window
	Logs         *bool  `json:"logs,omitempty"`          // nil = default (on)
}

func (s *REST) handleInvestigate(w http.ResponseWriter, r *http.Request) {
	var body investigateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	target, err := parseRef(body.Target, body.Namespace)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	req := &api.InvestigationRequest{Target: target, Window: api.Since(defaultWindow)}
	if body.SinceMinutes > 0 {
		req.Window = api.Window{Start: time.Now().UTC().Add(-time.Duration(body.SinceMinutes) * time.Minute), End: time.Now().UTC()}
	}
	if body.Logs != nil {
		req.Scope = api.ScopeOptions{Logs: *body.Logs}
	}
	res, err := s.Inv.Investigate(r.Context(), req)
	if err != nil {
		investigationErr.Add(1)
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	investigations.Add(1)
	investigationsOK.Add(1)
	// Record every investigation (replay substrate) -
	// same behavior as the CLI.
	if s.Store != nil {
		inc := record.BuildIncident(engine.Version, req, res, s.ClusterID)
		if s.ClusterUID != nil {
			inc.Meta.ClusterUID = s.ClusterUID(r.Context())
		}
		if id, serr := s.Store.Save(inc); serr == nil {
			res.Meta.RecordID = id
		}
		res.SeenBefore = memory.SeenBefore(s.Store, inc, time.Now())
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *REST) handleListIncidents(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		writeErr(w, http.StatusNotFound, "no incident store configured")
		return
	}
	ids, err := s.Store.List()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if r.URL.Query().Get("view") == "summary" {
		s.handleIncidentRows(w, r, ids)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"incidents": ids})
}

func (s *REST) handleGetIncident(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil {
		writeErr(w, http.StatusNotFound, "no incident store configured")
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "missing incident id")
		return
	}
	inc, err := s.Store.LoadID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("incident %q: %v", id, err))
		return
	}
	writeJSON(w, http.StatusOK, inc)
}

// kinds are the names a target kind can have. They tell the two three-part
// forms apart.
var kinds = map[string]bool{
	"pod": true, "po": true, "deployment": true, "deploy": true, "service": true, "svc": true,
	"statefulset": true, "sts": true, "daemonset": true, "ds": true, "namespace": true, "ns": true,
	"job": true, "cronjob": true, "cj": true, "node": true, "no": true,
	"ingress": true, "ing": true, "httproute": true, "gateway": true, "gtw": true, "certificate": true, "cert": true,
	"hpa": true, "horizontalpodautoscaler": true,
}

// namespaceFirst reports the older form. "app" and "application" are kinds, and
// common names of a namespace too.
func namespaceFirst(a, b string) bool {
	if kinds[strings.ToLower(a)] {
		return false
	}
	return kinds[strings.ToLower(b)] || model.IsUpdateKind(b) && !model.IsUpdateKind(a)
}

// parseRef accepts "kind/name", "kind/namespace/name" (the form incident
// records and the CLI use), and the older "namespace/kind/name".
func parseRef(raw, namespace string) (model.ResourceRef, error) {
	ref := model.ResourceRef{Namespace: namespace}
	parts := strings.Split(raw, "/")
	switch len(parts) {
	case 2:
		ref.Kind, ref.Name = parts[0], parts[1]
	case 3:
		ref.Kind, ref.Namespace, ref.Name = parts[0], parts[1], parts[2]
		if namespaceFirst(parts[0], parts[1]) {
			ref.Namespace, ref.Kind = parts[0], parts[1]
		}
		if ref.Namespace == "" { // "pod//name"
			ref.Namespace = namespace
		}
	default:
		return ref, fmt.Errorf("target %q: want kind/name or kind/namespace/name", raw)
	}
	if ref.Kind == "" || ref.Name == "" {
		return ref, fmt.Errorf("target %q: empty kind or name", raw)
	}
	switch model.CanonicalKind(ref.Kind) {
	case "namespace":
		ref.Kind, ref.Namespace = "namespace", ref.Name // it is in no other one
	case "node":
		ref.Kind, ref.Namespace = "node", "" // it is in none
	}
	return ref, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// withLogging emits the access line. Text mode prints the historic line to
// stdout; structured mode (KUBETECTIVE_LOG_FORMAT / --log-format) logs to
// slog instead, keeping stdout free for the web UI's needs.
func withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		dur := time.Since(start)
		if logging.Enabled() {
			slog.Info("request",
				"method", r.Method,
				"path", r.URL.Path,
				"remote", r.RemoteAddr,
				"status", rec.status,
				"duration_ms", dur.Milliseconds(),
			)
			return
		}
		fmt.Printf("%s %s %s (%s)\n", r.Method, r.URL.EscapedPath(), r.RemoteAddr, dur.Round(time.Millisecond))
	})
}

// statusRecorder captures the response status for logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

package server

import (
	"expvar"
	"net/http"
)

// Self-telemetry (roadmap v0.8): investigation counters exposed as expvar
// on GET /metrics. Read-only, no auth, documented as localhost telemetry.
var (
	investigations   = expvar.NewInt("kubetective_investigations_total")
	investigationErr = expvar.NewInt("kubetective_investigation_errors_total")
	investigationsOK = expvar.NewInt("kubetective_investigations_ok_total")
)

func (s *REST) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	expvar.Handler().ServeHTTP(w, r)
}

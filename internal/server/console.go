package server

import (
	"embed"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/GlediLami/kubetective/internal/action"
	"github.com/GlediLami/kubetective/internal/memory"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The console is the web UI of `kubetective serve`. It is plain HTML, CSS and
// JavaScript without a build step, embedded in the binary, and it loads nothing
// from other hosts. It only reads: remediation stays in the CLI.
//
//go:embed ui
var uiFiles embed.FS

// consoleRows bounds how many records the incident list replays.
const consoleRows = 200

// IncidentRow is one line of the incident list.
type IncidentRow struct {
	ID         string                   `json:"id"`
	Created    *time.Time               `json:"created,omitempty"`
	Target     string                   `json:"target"`
	ClusterID  string                   `json:"cluster_id,omitempty"`
	Status     string                   `json:"status"`
	Severity   model.Severity           `json:"severity"`
	Confidence float64                  `json:"confidence"`
	Category   model.HypothesisCategory `json:"category,omitempty"`
	Cause      string                   `json:"cause"`
	Who        *model.Who               `json:"who,omitempty"`
	Resolved   bool                     `json:"resolved"`
	Error      string                   `json:"error,omitempty"`
}

// IncidentReport is a record, analyzed again by the running engine.
type IncidentReport struct {
	ID             string                   `json:"id"`
	Created        *time.Time               `json:"created,omitempty"`
	ClusterID      string                   `json:"cluster_id,omitempty"`
	RecordedEngine string                   `json:"recorded_engine,omitempty"`
	RecordedCause  string                   `json:"recorded_cause,omitempty"`
	Resolution     *model.Resolution        `json:"resolution,omitempty"`
	Tried          *model.Resolution        `json:"tried,omitempty"`
	Actions        []action.Action          `json:"actions,omitempty"`
	Result         *api.InvestigationResult `json:"result"`
}

// rowCache keeps list rows until their record changes.
type rowCache struct {
	mu   sync.Mutex
	rows map[string]cachedRow
}

type cachedRow struct {
	stamp string
	row   IncidentRow
}

func created(id string) *time.Time {
	if t := record.Created(id); !t.IsZero() {
		return &t
	}
	return nil
}

func (s *REST) row(r *http.Request, id string) IncidentRow {
	stamp := s.Store.Stamp(id)
	s.cache.mu.Lock()
	c, ok := s.cache.rows[id]
	s.cache.mu.Unlock()
	if ok && stamp != "" && c.stamp == stamp {
		return c.row
	}
	row := IncidentRow{ID: id, Created: created(id)}
	inc, err := s.Store.LoadID(id)
	if err == nil {
		row.Target, row.ClusterID, row.Resolved = inc.Meta.Target, inc.Meta.ClusterID, inc.Resolution != nil
		var res *api.InvestigationResult
		if res, err = s.Replay(r.Context(), inc); err == nil {
			row.Status, row.Severity, row.Confidence = res.Incident.Status, res.Incident.Severity, res.Incident.Confidence
			row.Who = res.Who
			if top := score.Top(res.Hypotheses); top != nil {
				row.Cause, row.Category = top.Claim, top.Category
			} else if len(res.Incident.Unexplained) > 0 {
				row.Cause = res.Incident.Unexplained[0]
			}
		}
	}
	if err != nil {
		row.Error = err.Error()
		return row // not cached: the next request may work
	}
	s.cache.mu.Lock()
	if s.cache.rows == nil {
		s.cache.rows = map[string]cachedRow{}
	}
	s.cache.rows[id] = cachedRow{stamp, row}
	s.cache.mu.Unlock()
	return row
}

// handleIncidentRows answers GET /v1/incidents?view=summary.
func (s *REST) handleIncidentRows(w http.ResponseWriter, r *http.Request, ids []string) {
	if s.Replay == nil {
		writeErr(w, http.StatusNotImplemented, "this server cannot replay records")
		return
	}
	// Newest first. Ids sort by name, which is by time only for generated ids.
	sort.SliceStable(ids, func(i, j int) bool { return record.Created(ids[i]).After(record.Created(ids[j])) })
	total := len(ids)
	if len(ids) > consoleRows {
		ids = ids[:consoleRows]
	}
	rows := make([]IncidentRow, 0, len(ids))
	for _, id := range ids {
		if r.Context().Err() != nil {
			return
		}
		rows = append(rows, s.row(r, id))
	}
	writeJSON(w, http.StatusOK, map[string]any{"incidents": ids, "items": rows, "total": total})
}

// handleIncidentReport answers GET /v1/incidents/{id}/report.
func (s *REST) handleIncidentReport(w http.ResponseWriter, r *http.Request) {
	if s.Store == nil || s.Replay == nil {
		writeErr(w, http.StatusNotFound, "no incident store configured")
		return
	}
	id := r.PathValue("id")
	inc, err := s.Store.LoadID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "incident not found: "+id)
		return
	}
	res, err := s.Replay(r.Context(), inc)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	res.Meta.RecordID = inc.ID
	at := record.Created(inc.ID)
	if at.IsZero() {
		at = time.Now()
	}
	res.SeenBefore = memory.SeenBefore(s.Store, inc, at)
	out := IncidentReport{
		ID: inc.ID, Created: created(inc.ID), ClusterID: inc.Meta.ClusterID, RecordedEngine: inc.Meta.EngineVersion,
		Resolution: inc.Resolution, Tried: inc.Tried, Actions: action.Plan(res), Result: res,
	}
	if inc.Result != nil {
		if top := score.Top(inc.Result.Hypotheses); top != nil {
			out.RecordedCause = top.Claim
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleScan answers POST /v1/scan. It reads the whole cluster, so a page on
// another site must not be able to start it: the JSON content type makes the
// browser ask for permission first, and this server never gives it.
func (s *REST) handleScan(w http.ResponseWriter, r *http.Request) {
	if s.Scan == nil {
		writeErr(w, http.StatusNotImplemented, "scan needs a live cluster")
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType, "send Content-Type: application/json")
		return
	}
	var body struct {
		Namespace string `json:"namespace"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	res, err := s.Scan(r.Context(), body.Namespace)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// consoleHeaders keep the page to its own origin. Records carry log lines and
// event messages, which are text from outside, so nothing inline may run.
func consoleHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
}

func (s *REST) handleConsole(w http.ResponseWriter, r *http.Request) {
	consoleHeaders(w)
	page, err := uiFiles.ReadFile("ui/index.html")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(page)
}

func consoleAssets() http.Handler {
	sub, err := fs.Sub(uiFiles, "ui")
	if err != nil {
		panic(err) // the directory is embedded at build time
	}
	files := http.StripPrefix("/ui/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		consoleHeaders(w)
		files.ServeHTTP(w, r)
	})
}

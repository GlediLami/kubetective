package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"time"

	"github.com/GlediLami/kubetective/internal/changes"
)

// changesRequest is what REST and MCP take.
type changesRequest struct {
	Namespace string `json:"namespace"`
	Since     string `json:"since"`
	Around    string `json:"around"`
	Limit     int    `json:"limit"`
	Page      string `json:"page"`
}

func (q changesRequest) options(now time.Time) (changes.Options, error) {
	opt := changes.Options{Namespace: q.Namespace, Limit: q.Limit, Page: q.Page, Now: now}
	if q.Since != "" {
		d, err := time.ParseDuration(q.Since)
		if err != nil || d <= 0 {
			return opt, fmt.Errorf("invalid since %q, use for example 30m or 6h", q.Since)
		}
		opt.Since = d
	}
	if q.Around != "" {
		at, err := changes.ParseTime(q.Around, now)
		if err != nil {
			return opt, err
		}
		opt.Around = at
	}
	return opt, opt.Check()
}

// handleChanges answers POST /v1/changes. Like a scan it reads the whole cluster,
// so it needs the JSON content type for the same reason.
func (s *REST) handleChanges(w http.ResponseWriter, r *http.Request) {
	if s.Changes == nil {
		writeErr(w, http.StatusNotImplemented, "changes needs a live cluster")
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType, "send Content-Type: application/json")
		return
	}
	var q changesRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&q); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	opt, err := q.options(time.Now())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.Changes(r.Context(), opt)
	if err != nil {
		code := http.StatusBadGateway
		if errors.Is(err, changes.ErrPage) {
			code = http.StatusBadRequest
		}
		writeErr(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res.Shared())
}

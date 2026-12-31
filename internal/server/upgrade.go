package server

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"

	"github.com/GlediLami/kubetective/internal/upgrade"
)

// UpgradeRequest is the body of POST /v1/upgrade-check, and what the MCP tool takes.
// Without node and selector it is every node.
type UpgradeRequest struct {
	Node     string `json:"node,omitempty"`
	Selector string `json:"selector,omitempty"`
	To       string `json:"to,omitempty"`
}

func (s *REST) handleUpgradeCheck(w http.ResponseWriter, r *http.Request) {
	if s.UpgradeCheck == nil {
		writeErr(w, http.StatusNotImplemented, "the upgrade check needs a live cluster")
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeErr(w, http.StatusUnsupportedMediaType, "send Content-Type: application/json")
		return
	}
	var body UpgradeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	res, err := s.UpgradeCheck(r.Context(), body)
	switch {
	case errors.Is(err, upgrade.ErrInput):
		writeErr(w, http.StatusBadRequest, err.Error())
	case err != nil:
		writeErr(w, http.StatusBadGateway, err.Error())
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

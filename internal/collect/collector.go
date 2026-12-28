// Package collect defines the collector boundary: raw data enters here and is
// normalized into Observations. Nothing raw (log lines, annotations, secrets)
// flows past this boundary.
package collect

import (
	"context"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// ScopePlan is what the engine hands a collector: the bounded worklist of
// resources plus collection options for this investigation. Prior holds the
// observations earlier collectors produced (staged collection) — e.g. the Prometheus collector derives pod targets from the
// Kubernetes collector's pod.state observations. EvidenceRequests carries the
// adaptive loop's targeted asks.
type ScopePlan struct {
	Targets []model.ResourceRef
	Window  api.Window
	// Now is the moment of the investigation. It stays the same across
	// collection rounds, so ages do not change an observation's identity.
	Now              time.Time
	Logs             bool
	MaxLogLines      int
	Prior            []model.Observation
	EvidenceRequests []model.EvidenceRequest
}

// WantsHint reports whether an analyzer requested evidence with the given
// query hint (e.g. "logs") — collectors honor what they understand.
func (s *ScopePlan) WantsHint(hint string) bool {
	for _, r := range s.EvidenceRequests {
		if r.QueryHint == hint {
			return true
		}
	}
	return false
}

// Collector normalizes one data source into Observations. A collector failure
// is recorded as an EvidenceGap by the engine — it must never fail the whole
// investigation.
type Collector interface {
	ID() string
	Collect(ctx context.Context, scope *ScopePlan) ([]model.Observation, []model.SourceRef, error)
}

// Registry holds the collectors wired into an engine instance.
type Registry struct {
	collectors []Collector
}

func NewRegistry() *Registry { return &Registry{} }

func (r *Registry) Register(c Collector) { r.collectors = append(r.collectors, c) }

func (r *Registry) All() []Collector { return r.collectors }

// Package cputhrottle finds probes that time out because the container's CPU
// limit leaves it too little time to answer. The process is healthy. The limit
// is the problem, and the probe is only where it shows.
package cputhrottle

import (
	"context"
	"fmt"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "cputhrottle" }
func (a *Analyzer) Name() string        { return "CPU Throttling" }
func (a *Analyzer) StatusLabel() string { return "CPUTHROTTLED" }

// Precedence is one above a failing probe, which it explains.
func (a *Analyzer) Precedence() int { return 3 }

func (a *Analyzer) Supports(o model.Observation) bool {
	return o.Kind == "event.recorded" && o.Payload["reason"] == "Unhealthy"
}

func commaAfter(note string) string {
	if note != "" {
		note += ","
	}
	return note
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	starved := analyze.CPUStarved(in.Observations)
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	done := map[string]bool{}
	for _, o := range in.Observations {
		key := o.Resource.String()
		s, ok := starved[key]
		if !ok || done[key] {
			continue
		}
		done[key] = true
		claim := fmt.Sprintf("CPU starvation: container %s is limited to %s CPU%s and its probes time out", s.Container, s.Limit, commaAfter(analyze.InjectedNote(in.Observations, o.Resource, s.Container, "cpu limit")))

		c := analyze.NewCase("cputhrottle", o.Resource.Name)
		c.For("timeouts", fmt.Sprintf("probe timed out ×%d", s.Timeouts), score.WeightCorroborating)
		if s.Ratio >= 0 {
			c.For("throttled", fmt.Sprintf("throttled in %.0f%% of CPU periods", s.Ratio*100), score.WeightPrimary)
		}
		c.For("limit", fmt.Sprintf("CPU limit is %s", s.Limit), score.WeightSupporting)
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatCPU))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{
			ID:          "cputhrottle." + o.Resource.Name,
			Analyzer:    a.ID(),
			Severity:    model.SevHigh,
			Title:       "CPU limit starves the container",
			Description: claim,
			Timestamp:   s.Last.Timestamp,
		})
	}
	return findings, hypotheses, evidence, nil
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

// Package serviceport finds a Service that has ready addresses and sends its traffic to a
// port where nobody listens. No API field says so, and it takes two independent signs.
package serviceport

import (
	"context"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "serviceport" }
func (a *Analyzer) Name() string        { return "Service Port" }
func (a *Analyzer) StatusLabel() string { return "WRONGPORT" }

// Precedence: a pod that fails is more urgent than one that nobody reaches.
func (a *Analyzer) Precedence() int { return 1 }

func (a *Analyzer) Supports(o model.Observation) bool { return o.Kind == "service.state" }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, d := range analyze.ListensElsewhere(in.Observations) {
		if d.Facts() < 2 {
			continue
		}
		c := analyze.NewCase("serviceport", d.Service.Name)
		if len(d.Refused) > 0 {
			c.For("refused", d.RefusedText(), score.WeightDecisive)
		}
		if len(d.Declared) > 0 {
			c.For("declared", d.DeclaredText(), score.WeightStrong)
		}
		if len(d.Probed) > 0 {
			c.For("probed", d.ProbedText(), score.WeightCorroborating)
		}
		hypotheses = append(hypotheses, c.Hypothesis(d.Claim(), model.CatService))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "serviceport." + d.Service.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Nobody listens on the port of the Service", Description: d.Claim()})
	}
	return findings, hypotheses, evidence, nil
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

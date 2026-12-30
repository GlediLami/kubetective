// Package readinessgate finds a pod whose containers are all ready while the pod
// is not: it waits for a condition that another controller has to set.
package readinessgate

import (
	"context"
	"fmt"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "readinessgate" }
func (a *Analyzer) Name() string        { return "Readiness Gate" }
func (a *Analyzer) StatusLabel() string { return "NOTREADY" }
func (a *Analyzer) Precedence() int     { return 2 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return len(analyze.ClosedGates(o)) > 0 }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		gates := strings.Join(analyze.ClosedGates(o), ", ")
		claim := fmt.Sprintf("The pod is not ready, although its containers are: nobody has set its readiness gate %s", gates)
		if why, _ := o.Payload["gate_message"].(string); why != "" {
			claim = fmt.Sprintf("The pod is not ready, although its containers are: its readiness gate %s is closed (%s)", gates, analyze.CleanLine(why))
		}
		c := analyze.NewCase("readinessgate", o.Resource.Name)
		c.For("gate", "the condition "+gates+" is not True", score.WeightDecisive)
		c.For("containers", "all containers are ready", score.WeightCorroborating)
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatReadinessGate))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "readinessgate." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Readiness gate is closed", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

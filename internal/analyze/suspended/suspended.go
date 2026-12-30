// Package suspended says that a Job or CronJob does not run because it was told
// not to.
package suspended

import (
	"context"
	"fmt"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "suspended" }
func (a *Analyzer) Name() string        { return "Suspended Job" }
func (a *Analyzer) StatusLabel() string { return "SUSPENDED" }
func (a *Analyzer) Precedence() int     { return 1 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool {
	return o.Payload["suspended"] == true && (o.Kind == "job.state" || o.Kind == "cronjob.state")
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	seen := map[string]bool{}
	for _, o := range in.Observations {
		if !a.Supports(o) || seen[o.Resource.String()] {
			continue
		}
		seen[o.Resource.String()] = true
		claim := fmt.Sprintf("%s is suspended, so it starts no pods until somebody resumes it", o.Resource)
		c := analyze.NewCase("suspended", o.Resource.Name)
		c.For("flag", "spec.suspend is true", score.WeightDecisive)
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatSuspended))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "suspended." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevWarning, Title: "Suspended", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

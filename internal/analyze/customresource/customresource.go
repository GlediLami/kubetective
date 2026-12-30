// Package customresource explains a broken pod by a custom resource it waits
// for: one that is not ready, or that no operator has looked at.
package customresource

import (
	"context"
	"fmt"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "customresource" }
func (a *Analyzer) Name() string        { return "Custom Resource Not Ready" }
func (a *Analyzer) StatusLabel() string { return "WAITSFORRESOURCE" }

// Precedence: a pod that crashes is reported as that.
func (a *Analyzer) Precedence() int { return 3 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return o.Kind == "customresource.state" }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	waits := analyze.WaitsForCustom(in.Observations)
	for _, o := range in.Observations {
		r, ok := waits[o.Resource.String()]
		if !ok || r.Observation.ID != o.ID {
			continue
		}
		c := analyze.NewCase("customresource", o.Resource.Name)
		if r.Missing {
			weight := score.WeightCorroborating
			if r.Creates {
				weight = score.WeightPrimary
			}
			c.For("link", fmt.Sprintf("%s %s is missing, and %s names it", r.LinkKind, r.Link, r.Name()), weight)
		} else {
			c.For("link", fmt.Sprintf("this pod calls the host %s, and there is a %s with that name", r.Link, r.Kind), score.WeightCorroborating)
		}
		state := fmt.Sprintf("%s has no status: no operator has looked at it", r.Name())
		why := "no operator has looked at it"
		if r.Ready != "none" {
			state = fmt.Sprintf("%s is not ready (%s): %s", r.Name(), r.Reason, analyze.CleanLine(r.Message))
			why = r.Reason
			if r.Message != "" {
				why += ": " + analyze.CleanLine(r.Message)
			}
		}
		c.For("state", state, score.WeightDecisive)
		if r.Operator != "" {
			c.For("operator", fmt.Sprintf("%s, which looks like its operator, is down (%s)", r.Operator, r.OperatorProblem), score.WeightCorroborating)
			why += fmt.Sprintf(", probably because its operator %s is down (%s)", r.Operator, r.OperatorProblem)
		}
		claim := fmt.Sprintf("This pod waits for %s, which is not ready: %s", r.Name(), why)
		if r.Missing {
			claim = fmt.Sprintf("%s %s is missing, and %s, which names it, is not ready: %s", r.LinkKind, r.Link, r.Name(), why)
			if r.Creates {
				claim = fmt.Sprintf("%s %s is missing, because %s, which should provide it, is not ready: %s", r.LinkKind, r.Link, r.Name(), why)
			}
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatCustomResource))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "customresource." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "A custom resource is not ready", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

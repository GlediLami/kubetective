// Package drain finds a node that cannot be drained, because a
// PodDisruptionBudget allows no eviction.
package drain

import (
	"context"
	"fmt"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "drain" }
func (a *Analyzer) Name() string        { return "Blocked Drain" }
func (a *Analyzer) StatusLabel() string { return "DRAINBLOCKED" }
func (a *Analyzer) Precedence() int     { return 1 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return o.Kind == "pdb.blocking" }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	done := map[string]bool{}
	broken := analyze.BrokenPods(in.Observations)
	for _, o := range in.Observations {
		if !a.Supports(o) || done[o.Resource.String()] {
			continue
		}
		done[o.Resource.String()] = true
		node, _ := o.Payload["node"].(string)
		rule, _ := o.Payload["rule"].(string)
		healthy, _ := analyze.PayloadInt64(o.Payload, "healthy")
		needed, _ := analyze.PayloadInt64(o.Payload, "desired_healthy")
		expected, _ := analyze.PayloadInt64(o.Payload, "expected")

		c := analyze.NewCase("drain", o.Resource.Name)
		c.For("budget", fmt.Sprintf("0 evictions allowed: %d of %d pods are healthy and %d must be (%s)", healthy, expected, needed, rule), score.WeightDecisive)
		c.For("node", fmt.Sprintf("node %s is cordoned, and a pod of the budget still runs there", node), score.WeightStrong)
		claim := fmt.Sprintf("The drain of node %s cannot finish: PodDisruptionBudget %s allows no eviction (%s, and there are %d pods)", node, o.Resource.Name, rule, expected)
		if healthy < expected && needed < expected {
			// With all pods healthy there would be room.
			c.Against("unhealthy", fmt.Sprintf("%d of %d pods are not healthy, and that is what uses up the budget", expected-healthy, expected), score.WeightCorroborating)
			claim = fmt.Sprintf("The drain of node %s cannot finish: PodDisruptionBudget %s has no room, because %d of %d pods are not healthy", node, o.Resource.Name, expected-healthy, expected)
		}
		if broken {
			c.Against("pods", "pods are broken, and a drain does not break them", score.WeightCorroborating)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatDrain))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "drain." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevWarning, Title: "Node cannot be drained", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

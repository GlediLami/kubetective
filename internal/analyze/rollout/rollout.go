// Package rollout finds a new version that does not reach the pods, because the
// workload is paused or its update strategy holds the pods back. All pods look
// healthy then, and still run the old version.
package rollout

import (
	"context"
	"fmt"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "rollout" }
func (a *Analyzer) Name() string        { return "Held Rollout" }
func (a *Analyzer) StatusLabel() string { return "ROLLOUTHELD" }

// Precedence: any failing pod is more urgent than an old version that works.
func (a *Analyzer) Precedence() int { return 1 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool {
	return (o.Kind == "deployment.state" && o.Payload["paused"] == true && o.Payload["context"] != true) ||
		(o.Kind == "workload.state" && o.Payload["rollout_pending"] == true)
}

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
		desired, _ := analyze.PayloadInt64(o.Payload, "desired_replicas")
		updated, _ := analyze.PayloadInt64(o.Payload, "updated_replicas")
		partition, _ := analyze.PayloadInt64(o.Payload, "partition")
		strategy, _ := o.Payload["strategy"].(string)
		if desired == 0 || updated >= desired {
			continue
		}
		c := analyze.NewCase("rollout", o.Resource.Name)
		pods := fmt.Sprintf("%d of %d pods run the new version", updated, desired)
		claim := ""
		switch {
		case o.Kind == "deployment.state":
			what := analyze.ChangeText(o)
			if what == "" {
				continue // paused, with nothing waiting
			}
			claim = fmt.Sprintf("The rollout of %s is paused, so its new version does not reach the pods (changed: %s)", o.Resource, what)
			c.For("held", "the Deployment is paused", score.WeightDecisive)
			c.For("behind", pods, score.WeightStrong)
		case strategy == "OnDelete":
			claim = fmt.Sprintf("%s has the update strategy OnDelete, so a pod gets the new version only after somebody deletes it", o.Resource)
			c.For("held", "update strategy OnDelete", score.WeightDecisive)
			c.For("behind", pods, score.WeightStrong)
		case partition >= desired:
			claim = fmt.Sprintf("The update strategy of %s has partition %d, so none of its %d pods gets the new version", o.Resource, partition, desired)
			c.For("held", fmt.Sprintf("partition %d, and only pods from that number on are updated", partition), score.WeightDecisive)
			c.For("behind", pods, score.WeightStrong)
		case partition > 0 && updated >= desired-partition:
			// A canary. It does what it was told to, so this is only a hint.
			claim = fmt.Sprintf("The update strategy of %s has partition %d, so the pods 0 to %d keep the old version", o.Resource, partition, partition-1)
			c.For("held", fmt.Sprintf("partition %d", partition), score.WeightSupporting)
		default:
			continue // on its way, or stopped by a pod that fails
		}
		if broken {
			c.Against("pods", "pods are broken, and holding back a version does not break them", score.WeightPrimary)
		}
		done[o.Resource.String()] = true
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatRollout))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "rollout." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevWarning, Title: "New version is not rolled out", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

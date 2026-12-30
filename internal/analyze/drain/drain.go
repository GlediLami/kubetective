// Package drain finds a node that cannot be drained, because a
// PodDisruptionBudget allows no eviction or a pod has more than one.
package drain

import (
	"context"
	"fmt"
	"strings"
	"time"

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

func (a *Analyzer) Supports(o model.Observation) bool {
	return o.Kind == "pdb.blocking" || o.Kind == "pdb.overlap"
}

// uncounted says why the numbers of a budget mean nothing, by the state of the fact.
var uncounted = map[string]string{
	"cannot-count":  "cannot count its pods",
	"not-yet":       "has not counted its pods since it was made or changed",
	"no-controller": "counts only pods of a controller, and its pods have none",
	"behind":        "still counts pods as not healthy that are ready",
	"shared":        "still counts pods as not healthy that are ready, and another budget selects some of them too",
}

// Hints names a budget whose status is older than its last change. It allows no
// eviction yet, and that is no verdict about the drain.
func (a *Analyzer) Hints(obs []model.Observation) (out []model.EvidenceGap) {
	done := map[string]bool{}
	for _, o := range obs {
		if o.Kind != "pdb.uncounted" || done[o.Resource.String()] {
			continue
		}
		done[o.Resource.String()] = true
		age, _ := analyze.PayloadInt64(o.Payload, "age_seconds")
		what, its := "PodDisruptionBudget "+o.Resource.Name+" was made or changed", "its pods"
		if text(o, "state") == "behind" {
			what, its = "the pods of PodDisruptionBudget "+o.Resource.Name+" became ready", "them"
		}
		out = append(out, model.EvidenceGap{Category: "too-early", Expected: "PodDisruptionBudget " + o.Resource.Name + ", which changed a moment ago",
			Description: fmt.Sprintf("too early to judge: %s %s ago, and Kubernetes has not counted %s yet. Nobody knows whether it holds up the drain of node %s. Ask again in a minute",
				what, analyze.Moments(time.Duration(age)*time.Second), its, text(o, "node"))})
	}
	return out
}

func text(o model.Observation, k string) string { s, _ := o.Payload[k].(string); return s }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	done := map[string]bool{}
	broken := analyze.BrokenPods(in.Observations)
	add := func(c *analyze.Case, o model.Observation, claim string) {
		if broken {
			c.Against("pods", "pods are broken, and a drain does not break them", score.WeightCorroborating)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatDrain))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "drain." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevWarning, Title: "Node cannot be drained", Description: claim, Timestamp: o.Timestamp})
	}
	for _, o := range in.Observations {
		if !a.Supports(o) || done[o.Resource.String()] {
			continue
		}
		done[o.Resource.String()] = true
		if o.Kind == "pdb.overlap" {
			c, claim := overlap(o)
			add(c, o, claim)
			continue
		}
		node, _ := o.Payload["node"].(string)
		rule, _ := o.Payload["rule"].(string)
		healthy, _ := analyze.PayloadInt64(o.Payload, "healthy")
		needed, _ := analyze.PayloadInt64(o.Payload, "desired_healthy")
		expected, _ := analyze.PayloadInt64(o.Payload, "expected")

		c := analyze.NewCase("drain", o.Resource.Name)
		c.For("budget", fmt.Sprintf("0 evictions allowed: %d of %d pods are healthy and %d must be (%s)", healthy, expected, needed, rule), score.WeightDecisive)
		onNode := fmt.Sprintf("node %s is cordoned, and a pod of the budget still runs there", node)
		c.For("node", onNode, score.WeightStrong)
		claim := fmt.Sprintf("The drain of node %s cannot finish: PodDisruptionBudget %s allows no eviction (%s, and there are %d pods)", node, o.Resource.Name, rule, expected)
		if healthy < expected && needed < expected {
			// With all pods healthy there would be room.
			c.Against("unhealthy", fmt.Sprintf("%d of %d pods are not healthy, and that is what uses up the budget", expected-healthy, expected), score.WeightCorroborating)
			claim = fmt.Sprintf("The drain of node %s cannot finish: PodDisruptionBudget %s has no room, because %d of %d pods are not healthy", node, o.Resource.Name, expected-healthy, expected)
		}
		if why := uncounted[text(o, "state")]; why != "" {
			fact := "0 evictions allowed: the budget " + why
			if m := text(o, "message"); m != "" {
				fact += ": " + analyze.Short(m, 160)
			}
			c = analyze.NewCase("drain", o.Resource.Name)
			c.For("budget", fact, score.WeightDecisive)
			c.For("node", onNode, score.WeightStrong)
			claim = fmt.Sprintf("The drain of node %s cannot finish: PodDisruptionBudget %s allows no eviction, because it %s", node, o.Resource.Name, why)
		}
		add(c, o, claim)
	}
	return findings, hypotheses, evidence, nil
}

// overlap explains a pod that more than one budget selects. The numbers of the budgets
// do not matter then.
func overlap(o model.Observation) (*analyze.Case, string) {
	node, names := text(o, "node"), strings.Join(analyze.PayloadStrings(o.Payload, "budgets"), " and ")
	c := analyze.NewCase("drainoverlap", o.Resource.Name)
	c.For("several", fmt.Sprintf("the PodDisruptionBudgets %s select the same pods", names), score.WeightDecisive)
	c.For("node", fmt.Sprintf("node %s is cordoned, and pod %s still runs there", node, text(o, "pod")), score.WeightStrong)
	return c, fmt.Sprintf("The drain of node %s cannot finish: the PodDisruptionBudgets %s select the same pods of %s, and Kubernetes evicts no pod that has more than one", node, names, o.Resource)
}

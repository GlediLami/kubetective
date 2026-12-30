// Package nodenotready finds pods whose node stopped working. The containers
// keep their last known state, so the pod itself can look healthy.
package nodenotready

import (
	"context"
	"fmt"
	"sort"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

// leaseLate is the lease duration of a kubelet in seconds.
const leaseLate = 40

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "nodenotready" }
func (a *Analyzer) Name() string        { return "Node Not Ready" }
func (a *Analyzer) StatusLabel() string { return "NODENOTREADY" }

// Precedence: a dead node explains everything on it, node pressure included.
func (a *Analyzer) Precedence() int { return 9 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return analyze.NodeDown(o) }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	pods, waiting := map[string]int{}, map[string]int{}
	for _, o := range in.Observations {
		if o.Kind == "pod.state" {
			node, _ := o.Payload["node"].(string)
			pods[node]++
		}
		if o.Kind == "scheduling.nodes" && analyze.OnlyDownNodes(o) {
			for _, n := range analyze.PayloadStrings(o.Payload, "down_nodes") {
				waiting[n]++
			}
		}
	}
	down := map[string]model.Observation{}
	for _, o := range in.Observations {
		if a.Supports(o) {
			down[o.Resource.Name] = o
		}
	}
	names := make([]string, 0, len(down))
	for n := range down {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		o := down[n]
		status, _ := o.Payload["status"].(string)
		reason, _ := o.Payload["reason"].(string)
		msg, _ := o.Payload["message"].(string)
		claim := fmt.Sprintf("Node %s is not ready", n)
		if why := analyze.NotReadyWhy(o); why != "" {
			claim += ": " + why
		} else if reason != "" {
			claim += " (" + reason + ")"
		}
		if !o.Timestamp.IsZero() {
			claim += ", since " + o.Timestamp.UTC().Format("2006-01-02 15:04 UTC")
		}
		c := analyze.NewCase("nodenotready", n)
		c.For("condition", fmt.Sprintf("node condition: Ready=%s", status), score.WeightDecisive)
		if msg != "" {
			c.For("message", "node: "+analyze.Message(msg), score.WeightSupporting)
		}
		more(c, o, in.Observations)
		if k := pods[n]; k > 0 {
			c.For("pods", fmt.Sprintf("%d of the pods looked at run on it", k), score.WeightSupporting)
		}
		if k := waiting[n]; k > 0 {
			c.For("waiting", fmt.Sprintf("%d of the pods looked at stay Pending, because no other node fits them", k), score.WeightSupporting)
			claim += ". Pods stay Pending, because no other node fits them"
		}
		pod, lead, before := analyze.FailedBefore(in.Observations, n, o.Timestamp)
		if before {
			c.Against("before", analyze.BeforeNode(pod, lead), score.WeightDecisive)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatNodeDown))
		evidence = append(evidence, c.Evidence()...)
		if before {
			continue // the status of the target is the one of its own fault
		}
		findings = append(findings, model.Finding{ID: "nodenotready." + n, Analyzer: a.ID(), Severity: model.SevCritical, Title: "Node not ready", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

// more adds what only the investigation of a node reads: the last sign of life and
// the events of the node.
func more(c *analyze.Case, down model.Observation, obs []model.Observation) {
	told := false
	for _, o := range obs {
		if o.Resource != down.Resource {
			continue
		}
		age, known := analyze.PayloadInt64(o.Payload, "lease_age_seconds")
		switch {
		case o.Kind == "node.state" && o.Payload["lease_missing"] == true && down.Payload["status"] == "Unknown":
			c.For("lease", "it has no lease, so its kubelet never came up, or the node is gone", score.WeightContextual)
		case o.Kind == "node.state" && known && age > leaseLate:
			c.For("lease", fmt.Sprintf("the kubelet last renewed its lease %s ago, and it does so every 10 seconds", analyze.Span(age)), score.WeightContextual)
		case o.Kind == "node.state" && known && down.Payload["status"] == "False":
			c.For("lease", fmt.Sprintf("the kubelet still renews its lease (%s ago), so it runs and reaches the API server", analyze.Span(age)), score.WeightContextual)
		case analyze.NodeTrouble(o) && !told:
			told = true
			msg, _ := o.Payload["message"].(string)
			c.For("event", fmt.Sprintf("%v: %s", o.Payload["reason"], analyze.Short(msg, 160)), score.WeightContextual)
		}
	}
}

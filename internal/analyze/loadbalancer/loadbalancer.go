// Package loadbalancer finds Services of type LoadBalancer that never got an
// external address (EXTERNAL-IP <pending>).
package loadbalancer

import (
	"context"
	"fmt"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "loadbalancer" }
func (a *Analyzer) Name() string        { return "Load Balancer Pending" }
func (a *Analyzer) StatusLabel() string { return "LBPENDING" }

// Precedence: broken pods behind the service matter more than its address.
func (a *Analyzer) Precedence() int { return 2 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

var failures = map[string]bool{"SyncLoadBalancerFailed": true, "AllocationFailed": true, "CreatingLoadBalancerFailed": true, "FailedBuildModel": true, "FailedDeployModel": true}

func (a *Analyzer) Supports(o model.Observation) bool { return analyze.LoadBalancerPending(o) }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		var failed, spoke *model.Observation
		for i := range in.Observations {
			e := &in.Observations[i]
			if e.Kind != "event.recorded" || e.Resource != o.Resource {
				continue
			}
			spoke = e
			if r, _ := e.Payload["reason"].(string); failures[r] {
				failed = e
			}
		}
		name := o.Resource.Name
		c := analyze.NewCase("loadbalancer", name)
		c.For("pending", "type LoadBalancer without an external address", score.WeightPrimary)
		claim := fmt.Sprintf("Service %s has no external address: ", name)
		switch {
		case failed != nil:
			msg, _ := failed.Payload["message"].(string)
			claim += "the load balancer controller reports an error"
			c.For("failure", "controller: "+analyze.Short(msg, 200), score.WeightDecisive)
		case spoke == nil:
			claim += "probably no load balancer controller handles it"
			// Events expire after an hour, so silence proves little for an old
			// service.
			if class, _ := o.Payload["class"].(string); class != "" {
				c.For("class", fmt.Sprintf("it asks for the load balancer class %q", class), score.WeightContextual)
			}
			c.Missing("events")
		default:
			claim += "the load balancer controller has not finished"
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatLoadBalancer))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "loadbalancer." + name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Load balancer pending", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

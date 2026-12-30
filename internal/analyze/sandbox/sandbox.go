// Package sandbox finds pods that get no network sandbox, which is almost
// always a problem of the network plugin (CNI) on the node.
package sandbox

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "sandbox" }
func (a *Analyzer) Name() string        { return "Pod Sandbox Failure" }
func (a *Analyzer) StatusLabel() string { return "SANDBOXFAILED" }

// Precedence: like a failed image pull, it explains why the pod is Pending.
func (a *Analyzer) Precedence() int { return 5 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

var ipRE = regexp.MustCompile(`(?i)no (?:more )?(?:available )?ip|failed to (?:allocate|assign) (?:for range|an? ip)|ip address(?:es)? (?:exhausted|available)|insufficient ip`)

func (a *Analyzer) Supports(o model.Observation) bool {
	return o.Kind == "event.recorded" && (o.Payload["reason"] == "FailedCreatePodSandBox" || o.Payload["reason"] == "NetworkNotReady")
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	waiting := analyze.NotStarted(in.Observations)
	last := map[string]model.Observation{}
	repeats := map[string]int64{}
	var order []string
	for _, o := range in.Observations {
		key := o.Resource.String()
		if !a.Supports(o) || !waiting[key] || analyze.KubeletDiskFull(o) { // a full disk is no network problem
			continue
		}
		if _, ok := last[key]; !ok {
			order = append(order, key)
		}
		if n, ok := analyze.PayloadInt64(o.Payload, "count"); ok {
			repeats[key] += n
		}
		last[key] = o
	}
	for _, key := range order {
		o := last[key]
		msg, _ := o.Payload["message"].(string)
		claim := "The pod gets no network: its sandbox cannot be created"
		switch {
		case ipRE.MatchString(msg):
			claim = "The pod gets no network: there is no free IP address"
		case strings.Contains(strings.ToLower(msg), "cni"):
			claim = "The pod gets no network: the network plugin (CNI) fails on its node"
		}
		c := analyze.NewCase("sandbox", o.Resource.Name)
		c.For("event", "kubelet: "+analyze.Short(strings.TrimSpace(msg), 200), score.WeightDecisive)
		c.For("waiting", "no container of the pod has started", score.WeightCorroborating)
		if repeats[key] > 2 {
			c.For("repeats", fmt.Sprintf("still failing after %d attempts", repeats[key]), score.WeightContextual)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatNetwork))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "sandbox." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Pod sandbox cannot be created", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

// Package certificate finds TLS certificates that expired or were never issued.
// It reads the status that cert-manager writes, never the Secret.
package certificate

import (
	"context"
	"fmt"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "certificate" }
func (a *Analyzer) Name() string        { return "TLS Certificate" }
func (a *Analyzer) StatusLabel() string { return "CERTIFICATE" }
func (a *Analyzer) Precedence() int     { return 2 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

// issueGrace is how long an issuer may take. A DNS challenge needs minutes.
const issueGrace = 10 * 60

// Broken reports a certificate that clients refuse, or that was never issued.
func Broken(o model.Observation) (expired, notIssued bool) {
	if o.Kind != "certificate.state" {
		return false, false
	}
	left, issued := analyze.PayloadInt64(o.Payload, "seconds_left")
	age, _ := analyze.PayloadInt64(o.Payload, "age_seconds")
	return issued && left <= 0, !issued && o.Payload["ready"] == false && age >= issueGrace
}

func (a *Analyzer) Supports(o model.Observation) bool {
	expired, notIssued := Broken(o)
	return expired || notIssued
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	pods := analyze.FailingPods(in.Observations)
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, o := range in.Observations {
		expired, notIssued := Broken(o)
		if !expired && !notIssued {
			continue
		}
		name := o.Resource.Name
		c := analyze.NewCase("certificate", name).From(o.ID)
		claim := fmt.Sprintf("Certificate %s was never issued", name)
		if expired {
			until, _ := o.Payload["not_after"].(string)
			if t, err := time.Parse(time.RFC3339, until); err == nil {
				until = t.UTC().Format("2006-01-02 15:04 UTC")
			}
			claim = fmt.Sprintf("Certificate %s expired on %s", name, until)
			c.For("expired", "valid until "+until, score.WeightDecisive)
		} else {
			c.For("missing", "cert-manager has not issued it", score.WeightPrimary)
		}
		if msg, _ := o.Payload["message"].(string); msg != "" && o.Payload["ready"] == false {
			c.For("message", "cert-manager: "+analyze.Short(msg, 200), score.WeightSupporting)
		}
		if len(pods) > 0 {
			c.From(pods...).Against("pods", "a pod fails as well, and a certificate for clients rarely causes that", score.WeightCorroborating)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatCertificate))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "certificate." + name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "TLS certificate problem", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

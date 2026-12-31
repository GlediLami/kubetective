// Package pvc implements the PersistentVolumeClaim analyzer: it activates on
// pvc.state observations and builds the "volume cannot bind" hypothesis when
// the claim is Pending/Lost or binding events report failures.
package pvc

import (
	"context"
	"fmt"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	weightPending = score.WeightPrimary
	weightEvent   = score.WeightCorroborating // FailedBinding / FailedMount event
	weightDown    = score.WeightStrong        // what has to make the volume does not run
	weightRequest = score.WeightContextual    // requested storage
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string   { return "pvc" }
func (a *Analyzer) Name() string { return "PersistentVolumeClaim Binding" }

// StatusLabel: an unbound claim is a more specific reason to be Pending than scheduling.
func (a *Analyzer) StatusLabel() string { return "PVCUNBOUND" }
func (a *Analyzer) Precedence() int     { return 6 }

func (a *Analyzer) Supports(o model.Observation) bool {
	if o.Kind == "pvc.state" {
		phase, _ := o.Payload["phase"].(string)
		return phase == "Pending" || phase == "Lost"
	}
	if o.Kind == "event.recorded" {
		reason, _ := o.Payload["reason"].(string)
		return reason == "FailedBinding" || reason == "FailedMount" || reason == "ProvisioningFailed"
	}
	return false
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	type claim struct {
		state   model.Observation
		events  []model.Observation
		request string
	}
	claims := map[string]*claim{}
	var order []string

	for _, o := range in.Observations {
		if o.Kind == "pvc.state" && a.Supports(o) {
			key := o.Resource.String()
			if claims[key] == nil {
				claims[key] = &claim{}
				order = append(order, key)
			}
			claims[key].state = o
			if r, ok := o.Payload["requested"].(string); ok {
				claims[key].request = r
			}
		}
	}
	for _, o := range in.Observations {
		if o.Kind != "event.recorded" || !a.Supports(o) {
			continue
		}
		// Kubernetes names the kind in full in events.
		res := o.Resource
		if res.Kind == "persistentvolumeclaim" {
			res.Kind = "pvc"
		}
		if c := claims[res.String()]; c != nil {
			c.events = append(c.events, o)
		}
	}

	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence

	for _, key := range order {
		c := claims[key]
		if p, _ := analyze.ProvisionerOf(c.state); c.state.Payload["waits_for_scheduler"] == true && p.Problem == "" {
			continue // the pod comes first, and no scheduler has looked at it
		}
		res := c.state.Resource
		phase, _ := c.state.Payload["phase"].(string)
		msg := ""
		for _, e := range c.events {
			if m, ok := e.Payload["message"].(string); ok && m != "" {
				msg = m
				break
			}
		}

		findings = append(findings, model.Finding{
			ID:          fmt.Sprintf("pvc.%s", res.Name),
			Analyzer:    a.ID(),
			Severity:    model.SevHigh,
			Title:       fmt.Sprintf("PersistentVolumeClaim %s", phase),
			Description: msg,
			Timestamp:   c.state.Timestamp,
		})

		var terms []score.EvidenceTerm
		var evs []model.Evidence

		ePending := model.Evidence{
			ID:     fmt.Sprintf("pvc.%s.pending", res.Name),
			Claim:  "claim not bound",
			Weight: weightPending, Strength: 1.0,
		}
		evs = append(evs, ePending)
		terms = append(terms, score.EvidenceTerm{ID: ePending.ID, Label: fmt.Sprintf("claim phase %s (not Bound)", phase), Weight: weightPending, Strength: 1.0, Polarity: +1})

		if len(c.events) > 0 {
			eEvent := model.Evidence{
				ID:     fmt.Sprintf("pvc.%s.event", res.Name),
				Claim:  "binding failure event",
				Weight: weightEvent, Strength: 1.0,
			}
			evs = append(evs, eEvent)
			label := "binding failure event"
			if msg != "" {
				label = fmt.Sprintf("binding: %s", analyze.ShortMessage(msg, 120))
			}
			terms = append(terms, score.EvidenceTerm{ID: eEvent.ID, Label: label, Weight: weightEvent, Strength: 1.0, Polarity: +1})
		}
		if c.request != "" {
			eReq := model.Evidence{
				ID:     fmt.Sprintf("pvc.%s.request", res.Name),
				Claim:  "requested storage",
				Weight: weightRequest, Strength: 1.0,
			}
			evs = append(evs, eReq)
			terms = append(terms, score.EvidenceTerm{ID: eReq.ID, Label: fmt.Sprintf("requested storage: %s", c.request), Weight: weightRequest, Strength: 1.0, Polarity: +1})
		}

		claimText := fmt.Sprintf("PersistentVolumeClaim %s cannot bind", res.Name)
		if msg != "" {
			claimText += ": " + msg
		}
		if p, ok := analyze.ProvisionerOf(c.state); ok && (p.Problem != "" || msg == "" && p.Age >= analyze.StartupGrace) {
			key, weight := "provisioner", weightEvent
			if p.Problem != "" {
				key, weight = "provisionerdown", weightDown
			}
			if msg == "" {
				claimText = fmt.Sprintf("PersistentVolumeClaim %s has no volume", res.Name)
			}
			claimText += ". " + p.Text()
			e := model.Evidence{ID: fmt.Sprintf("pvc.%s.%s", res.Name, key), Claim: "who has to make the volume", Weight: weight, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: p.Text(), Weight: weight, Strength: 1.0, Polarity: +1})
		}
		h := model.Hypothesis{
			ID:       fmt.Sprintf("pvc.%s", res.Name),
			Claim:    claimText,
			Category: model.CatPVC,
			Status:   model.StatusLikely,
			Score:    breakdown(terms),
		}
		for _, e := range evs {
			h.Evidence = append(h.Evidence, e.ID)
		}
		hypotheses = append(hypotheses, h)
		evidence = append(evidence, evs...)
	}
	return findings, hypotheses, evidence, nil
}

func breakdown(terms []score.EvidenceTerm) *model.ScoreBreakdown {
	bd := score.Breakdown(model.Hypothesis{}, terms, 0)
	return &bd
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string {
	return fmt.Sprintf("%s: %s", f.Title, strings.ToLower(f.Description))
}

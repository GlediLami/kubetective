// Package service implements the service-endpoints analyzer: it activates on
// service.state observations and builds the "service has no ready endpoints"
// hypothesis - the 503 / selector-mismatch root cause.
package service

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	weightNoEndpoints = score.WeightPrimary
	weightMismatch    = score.WeightCorroborating // selector matches pods but endpoints are empty
	weightPods        = score.WeightContextual    // healthy pods that should be endpoints
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string   { return "service" }
func (a *Analyzer) Name() string { return "Service Endpoints" }

// StatusLabel: a routing fault, reported only when nothing else claims the card.
func (a *Analyzer) StatusLabel() string { return "NOENDPOINTS" }
func (a *Analyzer) Precedence() int     { return 1 }

func (a *Analyzer) Supports(o model.Observation) bool {
	return o.Kind == "service.state"
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	type svcState struct {
		obs       model.Observation
		readyPods int
	}
	svcs := map[string]*svcState{}
	var order []string

	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		key := o.Resource.String()
		if svcs[key] == nil {
			svcs[key] = &svcState{}
			order = append(order, key)
		}
		svcs[key].obs = o
	}
	// Healthy running pods in the same namespace (potential endpoints), and
	// pods that exist but are not Running - if every pod is down, empty
	// endpoints are a consequence rather than a selector fault.
	failingByNamespace := map[string]int{}
	for _, o := range in.Observations {
		if o.Kind != "pod.state" {
			continue
		}
		phase, _ := o.Payload["phase"].(string)
		if phase != "Running" {
			failingByNamespace[o.Resource.Namespace]++
			continue
		}
		for _, s := range svcs {
			if s.obs.Resource.Namespace == o.Resource.Namespace {
				s.readyPods++
			}
		}
	}

	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence

	for _, key := range order {
		s := svcs[key]
		res := s.obs.Resource
		ready, _ := analyze.PayloadInt64(s.obs.Payload, "ready_endpoints")
		total, _ := analyze.PayloadInt64(s.obs.Payload, "total_endpoints")
		if ports := analyze.PayloadStrings(s.obs.Payload, "missing_port_names"); len(ports) > 0 {
			claim := fmt.Sprintf("Service %s sends traffic to the port name %q, and no container of its pods has a port with that name", res.Name, strings.Join(ports, ", "))
			c := analyze.NewCase("service", res.Name)
			c.For("port", fmt.Sprintf("targetPort %q matches no container port", strings.Join(ports, ", ")), weightNoEndpoints+weightMismatch)
			if ready == 0 {
				c.For("noendpoints", "0 ready endpoints", weightPods)
			}
			hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatService))
			evidence = append(evidence, c.Evidence()...)
			findings = append(findings, model.Finding{ID: "service." + res.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Service points at a port that does not exist", Description: claim, Timestamp: s.obs.Timestamp})
			continue
		}
		if ready > 0 || analyze.WaitsForStart(s.obs, in.Observations) {
			continue // endpoints exist - nothing to diagnose
		}
		selector, _ := analyze.PayloadStringMap(s.obs.Payload, "selector")
		failingPods := failingByNamespace[res.Namespace]

		matching, counted := analyze.PayloadInt64(s.obs.Payload, "matching_pods")
		noMatch := counted && matching == 0 && len(selector) > 0
		// Addresses that exist but are not ready prove the selector works. The
		// pods behind it are the problem.
		mismatch := len(selector) > 0 && s.readyPods > 0 && total == 0 && !noMatch

		severity := model.SevWarning
		title := "Service has no ready endpoints"
		if mismatch {
			severity = model.SevHigh
			title = "Service selector mismatch - ready pods not in endpoints"
		}
		off, _ := s.obs.Payload["scaled_to_zero"].(string)
		if off != "" {
			claim := fmt.Sprintf("Service %s has no pods, because %s is scaled to 0", res.Name, off)
			c := analyze.NewCase("service", res.Name)
			c.For("scaled", off+" has the labels of the service and 0 replicas", weightNoEndpoints+weightMismatch)
			c.For("noendpoints", "0 ready endpoints", weightPods)
			if why := analyze.OnPurpose(s.obs); why != "" {
				claim += ". " + why
				c.For(analyze.ZeroKey(analyze.Idle(s.obs)), why, weightPods)
			}
			hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatScaledDown))
			evidence = append(evidence, c.Evidence()...)
			findings = append(findings, model.Finding{ID: "service." + res.Name, Analyzer: a.ID(), Severity: model.SevWarning, Title: "The workload behind the service is scaled to 0", Description: claim, Timestamp: s.obs.Timestamp})
			continue
		}
		if noMatch {
			severity = model.SevHigh
			title = "Service selector matches no pods"
		}

		findings = append(findings, model.Finding{
			ID:          fmt.Sprintf("service.%s", res.Name),
			Analyzer:    a.ID(),
			Severity:    severity,
			Title:       title,
			Description: fmt.Sprintf("service %s: %d endpoints (0 ready) while %d pod(s) run", res.Name, total, s.readyPods),
			Timestamp:   s.obs.Timestamp,
		})

		// Empty endpoints only indict the selector when healthy pods should have
		// been selected. If the selector finds pods that are not ready, or every
		// pod is down, the empty endpoints are a symptom. The finding stays, and
		// no cause is claimed.
		if total > 0 || (s.readyPods == 0 && failingPods > 0 && !noMatch) {
			continue
		}

		var terms []score.EvidenceTerm
		var evs []model.Evidence

		eNoEndpoints := model.Evidence{
			ID:     fmt.Sprintf("service.%s.noendpoints", res.Name),
			Claim:  "zero ready endpoints",
			Weight: weightNoEndpoints, Strength: 1.0,
		}
		evs = append(evs, eNoEndpoints)
		terms = append(terms, score.EvidenceTerm{ID: eNoEndpoints.ID, Label: fmt.Sprintf("0 ready endpoints (of %d)", total), Weight: weightNoEndpoints, Strength: 1.0, Polarity: +1})

		if mismatch {
			eMismatch := model.Evidence{
				ID:     fmt.Sprintf("service.%s.mismatch", res.Name),
				Claim:  "selector matches running pods, endpoints empty",
				Weight: weightMismatch, Strength: 1.0,
			}
			evs = append(evs, eMismatch)
			terms = append(terms, score.EvidenceTerm{ID: eMismatch.ID, Label: fmt.Sprintf("selector matches %d running pod(s) but endpoints are empty", s.readyPods), Weight: weightMismatch, Strength: 1.0, Polarity: +1})
		}
		if len(selector) > 0 {
			ePods := model.Evidence{
				ID:     fmt.Sprintf("service.%s.selector", res.Name),
				Claim:  "service selector",
				Weight: weightPods, Strength: 1.0,
			}
			evs = append(evs, ePods)
			terms = append(terms, score.EvidenceTerm{ID: ePods.ID, Label: fmt.Sprintf("selector: %s", fmtSelector(selector)), Weight: weightPods, Strength: 1.0, Polarity: +1})
		}

		if noMatch {
			e := model.Evidence{
				ID:     fmt.Sprintf("service.%s.nomatch", res.Name),
				Claim:  "selector matches no pods",
				Weight: weightMismatch, Strength: 1.0,
			}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "the selector matches no pod in the namespace", Weight: weightMismatch, Strength: 1.0, Polarity: +1})
		}

		claim := fmt.Sprintf("Service %s has no ready endpoints (%d pod(s) running)", res.Name, s.readyPods)
		if noMatch {
			claim = fmt.Sprintf("Service %s selects no pods: nothing in the namespace has the labels %s", res.Name, fmtSelector(selector))
		}
		h := model.Hypothesis{
			ID:       fmt.Sprintf("service.%s", res.Name),
			Claim:    claim,
			Category: model.CatService,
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

func fmtSelector(sel map[string]string) string {
	parts := make([]string, 0, len(sel))
	for k, v := range sel {
		parts = append(parts, k+"="+v)
	}
	sort.Strings(parts) // map order must not change the report
	return strings.Join(parts, ", ")
}

func breakdown(terms []score.EvidenceTerm) *model.ScoreBreakdown {
	bd := score.Breakdown(model.Hypothesis{}, terms, 0)
	return &bd
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string {
	return fmt.Sprintf("%s: %s", f.Title, f.Description)
}

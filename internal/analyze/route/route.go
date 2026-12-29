// Package route finds Ingresses, HTTPRoutes and Gateways that cannot lead
// traffic to a service, although its pods may be healthy.
package route

import (
	"context"
	"fmt"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "route" }
func (a *Analyzer) Name() string        { return "Ingress and Gateway" }
func (a *Analyzer) StatusLabel() string { return "ROUTEBROKEN" }

// Precedence: broken pods behind the route matter more than the route.
func (a *Analyzer) Precedence() int { return 2 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return len(Problems(o)) > 0 }

// Problem is one reason why a route or gateway does not work.
type Problem struct {
	Key, Text string
	Weight    float64
}

var kindNames = map[string]string{"ingress": "Ingress", "httproute": "HTTPRoute", "gateway": "Gateway"}

// Problems lists what is wrong with a route or gateway, the clearest first.
func Problems(o model.Observation) []Problem {
	var out []Problem
	add := func(key, text string, w float64) { out = append(out, Problem{key, text, w}) }
	age, _ := analyze.PayloadInt64(o.Payload, "age_seconds")
	class, _ := o.Payload["class"].(string)
	switch o.Kind {
	case "route.state":
		for _, b := range analyze.PayloadMaps(o.Payload, "backends") {
			svc, _ := b["service"].(string)
			if b["exists"] == false {
				add("backend", fmt.Sprintf("it sends traffic to Service %s, which does not exist", svc), score.WeightDecisive)
			}
		}
		for _, b := range analyze.PayloadMaps(o.Payload, "backends") {
			svc, _ := b["service"].(string)
			port, _ := b["port"].(string)
			if b["exists"] == true && b["port_exists"] == false {
				add("port", fmt.Sprintf("it sends traffic to port %s of Service %s, which has no such port", port, svc), score.WeightDecisive)
			}
		}
		if g := analyze.PayloadStrings(o.Payload, "missing_gateways"); len(g) > 0 {
			add("gateway", fmt.Sprintf("it attaches to Gateway %s, which does not exist", strings.Join(g, ", ")), score.WeightDecisive)
		}
		// A controller can serve an ingress without an IngressClass object, and it
		// then sets an address. Only without both is the class the problem.
		if o.Payload["class_exists"] == false && o.Payload["has_address"] == false && age >= analyze.StartupGrace {
			if class != "" {
				add("class", fmt.Sprintf("its ingress class %q does not exist, so no controller handles it", class), score.WeightDecisive)
			} else {
				add("class", "it names no ingress class and the cluster has no default one, so probably no controller handles it", score.WeightPrimary)
			}
		}
		if seen, ok := o.Payload["seen"].(bool); ok && !seen && age >= analyze.StartupGrace && len(out) == 0 {
			add("ignored", "no gateway controller has looked at it", score.WeightPrimary)
		}
	case "gateway.state":
		if class != "" && age < analyze.StartupGrace {
			return nil
		}
	default:
		return nil
	}
	for _, c := range analyze.PayloadMaps(o.Payload, "conditions") {
		get := func(k string) string { s, _ := c[k].(string); return s }
		if get("status") == "Unknown" {
			if age >= analyze.StartupGrace && len(out) == 0 {
				add("ignored", fmt.Sprintf("no gateway controller handles it (class %s)", class), score.WeightPrimary)
			}
			continue
		}
		text := fmt.Sprintf("the controller reports %s=%s", get("type"), get("status"))
		if l := get("listener"); l != "" {
			text = fmt.Sprintf("the controller reports %s=%s for listener %s", get("type"), get("status"), l)
		}
		if r := get("reason"); r != "" {
			text += " (" + r + ")"
		}
		if m := get("message"); m != "" {
			text += ": " + analyze.Short(m, 200)
		}
		add("condition", text, score.WeightDecisive)
	}
	// Several problems can share a key. Evidence ids must stay unique.
	seen := map[string]int{}
	for i := range out {
		if seen[out[i].Key]++; seen[out[i].Key] > 1 {
			out[i].Key += fmt.Sprint(seen[out[i].Key])
		}
	}
	return out
}

// maxProblems bounds the evidence for one route.
const maxProblems = 4

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	pods := analyze.FailingPods(in.Observations)
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, o := range in.Observations {
		ps := Problems(o)
		if len(ps) == 0 {
			continue
		}
		c := analyze.NewCase("route", o.Resource.Name).From(o.ID)
		for i, p := range ps {
			if i == maxProblems {
				break
			}
			w := p.Weight
			if i > 0 {
				w = score.WeightSupporting
			}
			c.For(p.Key, p.Text, w)
		}
		if len(pods) > 0 {
			c.From(pods...).Against("pods", "a pod fails as well, and a route cannot cause that", score.WeightCorroborating)
		}
		claim := fmt.Sprintf("%s %s does not work: %s", kindNames[o.Resource.Kind], o.Resource.Name, ps[0].Text)
		if len(ps) > 1 {
			claim += ". Also: " + ps[1].Text
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatRouting))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "route." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Traffic from outside does not arrive", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

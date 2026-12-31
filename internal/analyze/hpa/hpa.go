// Package hpa implements the HorizontalPodAutoscaler analyzer: it activates
// on hpa.state observations and flags when the workload is pinned at
// maxReplicas - the capacity-ceiling context that amplifies per-pod failures.
package hpa

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	weightAtMax = score.WeightPrimary
	weightScale = score.WeightSupporting // scaling attempted but pinned
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string   { return "hpa" }
func (a *Analyzer) Name() string { return "Horizontal Autoscaling" }

// This analyzer never claims the incident status card: amplifying context, never the card.
func (a *Analyzer) StatusLabel() string { return "" }
func (a *Analyzer) Precedence() int     { return 0 }

func (a *Analyzer) Supports(o model.Observation) bool {
	return o.Kind == "hpa.state"
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence

	unhealthy := false
	for _, s := range analyze.Symptoms(in.Observations) {
		unhealthy = unhealthy || s.Resource.Kind == "pod"
	}
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		if l, ok := o.Payload["lost_target"].(map[string]any); ok {
			f, h, e := a.lostTarget(o, l, unhealthy)
			findings, hypotheses, evidence = append(findings, f), append(hypotheses, h), append(evidence, e...)
			continue
		}
		if cond, ok := o.Payload["inactive"].(map[string]any); ok {
			f, h, e := a.inactive(o, cond, unhealthy)
			findings, hypotheses, evidence = append(findings, f), append(hypotheses, h), append(evidence, e...)
			continue
		}
		atMax, _ := o.Payload["at_max"].(bool)
		if !atMax {
			continue
		}
		max, _ := analyze.PayloadInt64(o.Payload, "max_replicas")
		current, _ := analyze.PayloadInt64(o.Payload, "current_replicas")
		desired, _ := analyze.PayloadInt64(o.Payload, "desired_replicas")
		workload, _ := o.Payload["workload"].(string)

		findings = append(findings, model.Finding{
			ID:          fmt.Sprintf("hpa.%s", o.Resource.Name),
			Analyzer:    a.ID(),
			Severity:    model.SevWarning,
			Title:       "HPA at max replicas",
			Description: fmt.Sprintf("workload %s pinned at %d replicas (desired %d) - scale-out is exhausted", workload, current, desired),
			Timestamp:   o.Timestamp,
		})

		var terms []score.EvidenceTerm
		var evs []model.Evidence

		eAtMax := model.Evidence{
			ID:     fmt.Sprintf("hpa.%s.atmax", o.Resource.Name),
			Claim:  "replicas at maximum",
			Weight: weightAtMax, Strength: 1.0,
		}
		evs = append(evs, eAtMax)
		terms = append(terms, score.EvidenceTerm{ID: eAtMax.ID, Label: fmt.Sprintf("replicas at max (%d/%d)", current, max), Weight: weightAtMax, Strength: 1.0, Polarity: +1})

		if desired < max && desired > 0 {
			eScale := model.Evidence{
				ID:     fmt.Sprintf("hpa.%s.scaling", o.Resource.Name),
				Claim:  "scaling in progress",
				Weight: weightScale, Strength: 1.0,
			}
			evs = append(evs, eScale)
			terms = append(terms, score.EvidenceTerm{ID: eScale.ID, Label: fmt.Sprintf("scaling toward %d replicas", desired), Weight: weightScale, Strength: 1.0, Polarity: +1})
		}

		h := model.Hypothesis{
			ID:       fmt.Sprintf("hpa.%s", o.Resource.Name),
			Claim:    fmt.Sprintf("Workload %s is pinned at the HPA maximum (%d replicas)", workload, max),
			Category: model.CatHPA,
			Status:   model.StatusCandidate, // context, not a root cause by itself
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

var (
	noRequestRE = regexp.MustCompile(`missing request for (\S+) in container (\S+)`)
	metricRE    = regexp.MustCompile(`unable to get (?:external |pods? |object )?metric (?:[^\s/]+/)?([^\s/:]+)`)
	noAPIRE     = regexp.MustCompile(`could not find the requested resource|unable to handle the request|service unavailable|not found|connection refused`)
)

// inactive explains an autoscaler that cannot compute a replica count, so the
// workload stays at the size it has.
func (a *Analyzer) inactive(o model.Observation, cond map[string]any, unhealthy bool) (model.Finding, model.Hypothesis, []model.Evidence) {
	msg, _ := cond["message"].(string)
	reason, _ := cond["reason"].(string)
	workload, _ := o.Payload["workload"].(string)
	name := "its metric"
	if m := metricRE.FindStringSubmatch(msg); m != nil {
		name = "the metric " + m[1]
	}
	why := analyze.CleanLine(msg)
	switch missing := noAPIRE.MatchString(msg); {
	case noRequestRE.MatchString(msg):
		m := noRequestRE.FindStringSubmatch(msg)
		why = fmt.Sprintf("container %s has no %s request, and the target is a percentage of that request", m[2], m[1])
	case strings.Contains(msg, "external metrics API") && missing:
		why = fmt.Sprintf("it cannot read %s, because no metrics adapter serves the external metrics API", name)
	case strings.Contains(msg, "custom metrics API") && missing:
		why = fmt.Sprintf("it cannot read %s, because no metrics adapter serves the custom metrics API", name)
	case strings.Contains(msg, "resource metrics API") && missing:
		why = "the resource metrics API does not answer. metrics-server is missing or broken"
	case strings.Contains(msg, "no metrics returned"):
		why = fmt.Sprintf("the metrics adapter knows no values for %s", name)
	}
	claim := fmt.Sprintf("The autoscaler %s cannot scale %s: %s", o.Resource.Name, workload, why)
	c := analyze.NewCase("hpa", o.Resource.Name)
	c.For("inactive", fmt.Sprintf("autoscaler condition %s: %s", reason, analyze.Message(msg)), score.WeightDecisive)
	c.For("replicas", fmt.Sprintf("%s stays at the size it has", workload), score.WeightSupporting)
	if unhealthy {
		c.Against("pods", "pods of the workload are broken, and a broken pod has no metrics", score.WeightStrong)
	}
	return model.Finding{ID: "hpa." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevWarning, Title: "Autoscaling does not work", Description: claim, Timestamp: o.Timestamp},
		c.Hypothesis(claim, model.CatAutoscaling), c.Evidence()
}

// lostTarget explains an autoscaler whose scaleTargetRef leads nowhere.
func (a *Analyzer) lostTarget(o model.Observation, l map[string]any, unhealthy bool) (model.Finding, model.Hypothesis, []model.Evidence) {
	name, _ := o.Payload["workload"].(string)
	kind, _ := l["target_kind"].(string)
	target := kind + " " + name
	why := fmt.Sprintf("its controller did not find the target %s. Whether it exists was not checked", target)
	switch l["problem"] {
	case "missing":
		why = fmt.Sprintf("its target %s does not exist", target)
	case "no-kind":
		version, _ := l["api_version"].(string)
		group, _, named := strings.Cut(version, "/")
		if group = "API group " + group; !named {
			group = "core API group"
		}
		why = fmt.Sprintf("its target is %s, and the cluster has no kind %s in the %s", target, kind, group)
	case "no-scale":
		why = fmt.Sprintf("the API has no scale for its target %s", target)
	}
	cond, _ := o.Payload["inactive"].(map[string]any)
	msg, _ := cond["message"].(string)
	claim := fmt.Sprintf("HorizontalPodAutoscaler %s cannot scale: %s", o.Resource.Name, why)
	c := analyze.NewCase("hpa", o.Resource.Name)
	c.For("target", "the autoscaler controller says: "+analyze.Message(msg), score.WeightDecisive)
	c.For("replicas", "nothing changes the number of replicas now", score.WeightSupporting)
	if s := analyze.PayloadStrings(l, "similar"); len(s) == 1 {
		how := "a similar name and no autoscaler"
		if strings.HasSuffix(s[0], "/"+name) {
			how = "that name and no autoscaler"
		}
		c.For("similar", s[0]+" has "+how, score.WeightContextual)
	}
	if unhealthy {
		c.Against("pods", "pods are broken, and the autoscaler does not explain that", score.WeightStrong)
	}
	return model.Finding{ID: "hpa." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevWarning, Title: "Autoscaler without a target", Description: claim, Timestamp: o.Timestamp},
		c.Hypothesis(claim, model.CatAutoscaling), c.Evidence()
}

func breakdown(terms []score.EvidenceTerm) *model.ScoreBreakdown {
	bd := score.Breakdown(model.Hypothesis{}, terms, 0)
	return &bd
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string {
	return fmt.Sprintf("%s: %s", f.Title, strings.ToLower(f.Description))
}

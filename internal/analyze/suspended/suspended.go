// Package suspended says that a workload does not run because it was told not
// to: a suspended Job or CronJob, or a workload that a controller scaled to 0.
package suspended

import (
	"context"
	"fmt"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "suspended" }
func (a *Analyzer) Name() string        { return "Suspended Workload" }
func (a *Analyzer) StatusLabel() string { return "SUSPENDED" }
func (a *Analyzer) Precedence() int     { return 1 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return isSuspended(o) || isHeldAtZero(o) }

func isSuspended(o model.Observation) bool {
	return o.Payload["suspended"] == true && (o.Kind == "job.state" || o.Kind == "cronjob.state")
}

// isHeldAtZero is a workload that a controller scaled to 0. Without the mark of a
// controller, 0 replicas are not a problem. While pods are left, they can have
// one of their own.
func isHeldAtZero(o model.Observation) bool {
	if o.Kind != "deployment.state" && o.Kind != "workload.state" {
		return false
	}
	left, _ := analyze.PayloadInt64(o.Payload, "replicas")
	return analyze.OnPurpose(o) != "" && !analyze.Idle(o) && left == 0
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	seen := map[string]bool{}
	for _, o := range in.Observations {
		if !a.Supports(o) || seen[o.Resource.String()] {
			continue
		}
		seen[o.Resource.String()] = true
		c := analyze.NewCase("suspended", o.Resource.Name)
		title, claim, cat := "Suspended", "", model.CatSuspended
		if isHeldAtZero(o) {
			why := analyze.OnPurpose(o)
			c.For("replicas", "it is scaled to 0", score.WeightPrimary)
			c.For("onpurpose", why, score.WeightCorroborating)
			title, claim, cat = "Scaled to 0 on purpose", fmt.Sprintf("%s is scaled to 0. %s", o.Resource, why), model.CatScaledDown
		} else {
			c.For("flag", "spec.suspend is true", score.WeightDecisive)
			title, claim = suspendedBy(o, c)
			if n, _ := analyze.PayloadInt64(o.Payload, "failed"); n > 0 {
				c.For("failed", fmt.Sprintf("%d of its pods failed before that", n), score.WeightContextual)
			}
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, cat))
		evidence = append(evidence, c.Evidence()...)
		severity := model.SevWarning
		if neverStarts(o) {
			severity = model.SevHigh
		}
		findings = append(findings, model.Finding{ID: "suspended." + o.Resource.Name, Analyzer: a.ID(), Severity: severity, Title: title, Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

func neverStarts(o model.Observation) bool {
	text := func(key string) string { s, _ := o.Payload[key].(string); return s }
	return analyze.NeverAdmitted(text("queue_state"), text("queue_reason"), text("queue_message")) != ""
}

// suspendedBy says who holds a Job back. The evidence keys matter: with one of
// queue, managedby and controller, internal/recommend does not advise to resume it.
// deactivated, missing, misconfigured and toobig say what to do in the queue.
func suspendedBy(o model.Observation, c *analyze.Case) (title, claim string) {
	text := func(key string) string { s, _ := o.Payload[key].(string); return s }
	if queue := text("queue"); queue != "" {
		c.For("queue", "its label kueue.x-k8s.io/queue-name is "+queue, score.WeightCorroborating)
		switch text("queue_state") {
		case "deactivated":
			c.For("deactivated", "its Kueue Workload has spec.active false", score.WeightContextual)
			title, claim = "Deactivated by its queue", fmt.Sprintf("%s is deactivated in the Kueue queue %s, so Kueue does not start it", o.Resource, queue)
		case "admitted":
			title, claim = "Admitted by its queue", fmt.Sprintf("%s is still suspended, and the Kueue queue %s has admitted it. Kueue starts it here, or in another cluster if it uses MultiKueue", o.Resource, queue)
		case "checks":
			title, claim = "Waits in a queue", fmt.Sprintf("%s has quota in the Kueue queue %s and waits for an admission check", o.Resource, queue)
		case "evicted":
			title, claim = "Waits in a queue", fmt.Sprintf("%s was stopped by Kueue and waits in the queue %s again", o.Resource, queue)
		default:
			if never := analyze.NeverAdmitted(text("queue_state"), text("queue_reason"), text("queue_message")); never != "" {
				c.For(never, "waiting does not help", score.WeightContextual)
				title, claim = "Never admitted by its queue", fmt.Sprintf("%s waits in the Kueue queue %s, and waiting does not help", o.Resource, queue)
				break
			}
			title, claim = "Waits in a queue", fmt.Sprintf("%s waits in the Kueue queue %s", o.Resource, queue)
		}
		why := analyze.Message(text("queue_message"))
		if why == "" {
			why = text("queue_reason")
		}
		if why != "" {
			c.For("reason", "Kueue says: "+why, score.WeightContextual)
			claim += ": " + why
		}
		return title, claim
	}
	if by := text("managed_by"); by != "" {
		c.For("managedby", "spec.managedBy is "+by, score.WeightCorroborating)
		return "Held by its controller", fmt.Sprintf("%s is suspended, and the controller %s decides when it runs", o.Resource, by)
	}
	if by := text("held_by"); by != "" {
		by = text("held_by_kind") + " " + by
		c.For("controller", "its controller is "+by, score.WeightCorroborating)
		return "Held by its controller", fmt.Sprintf("%s is suspended, and its controller %s decides when it runs", o.Resource, by)
	}
	return "Suspended", fmt.Sprintf("%s is suspended, so it starts no pods until somebody resumes it", o.Resource)
}

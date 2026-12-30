// Package createblocked finds workloads whose pods are refused by the API
// server: a quota, a policy, a webhook or a missing service account. There is
// no pod to look at, so everything that reads pods sees nothing wrong.
package createblocked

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

func (a *Analyzer) ID() string          { return "createblocked" }
func (a *Analyzer) Name() string        { return "Pod Creation Blocked" }
func (a *Analyzer) StatusLabel() string { return "CREATEBLOCKED" }

// Precedence: pods that were never created come before what happens inside pods.
func (a *Analyzer) Precedence() int { return 5 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

var (
	quotaRE    = regexp.MustCompile(`exceeded quota: ([^,]+), requested: (.+?), used: (.+?), limited: (.+)$`)
	policyRE   = regexp.MustCompile(`violates PodSecurity "([^"]+)"`)
	deniedRE   = regexp.MustCompile(`admission webhook "([^"]+)" denied the request`)
	admitRE    = regexp.MustCompile(`ValidatingAdmissionPolicy '([^']+)' with binding '[^']+' denied request: (.+)$`)
	callingRE  = regexp.MustCompile(`failed calling webhook "([^"]+)"`)
	accountRE  = regexp.MustCompile(`serviceaccount "([^"]+)" not found`)
	limitsRE   = regexp.MustCompile(`(?:maximum|minimum) (?:cpu|memory|ephemeral-storage) usage per (?:Container|Pod) is`)
	priorityRE = regexp.MustCompile(`no PriorityClass with name (\S+) was found`)
)

// why turns the message of the API server into a cause.
func why(msg string) string {
	if g := quotaRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("the quota %s is used up (requested %s, used %s, limit %s)", g[1], g[2], g[3], g[4])
	}
	if g := policyRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("the pod breaks the Pod Security level %q of the namespace", g[1])
	}
	if g := deniedRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("the admission webhook %s denied the pod", g[1])
	}
	if g := admitRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("the admission policy %s denied the pod: %s", g[1], g[2])
	}
	if g := callingRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("the admission webhook %s does not answer", g[1])
	}
	if g := accountRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("the service account %q does not exist", g[1])
	}
	if g := priorityRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("the priority class %s does not exist", g[1])
	}
	if limitsRE.MatchString(msg) {
		return "the pod is outside the LimitRange of the namespace"
	}
	return "the API server refuses them"
}

func (a *Analyzer) Supports(o model.Observation) bool {
	return o.Payload["reason"] == "FailedCreate" && o.Kind == "event.recorded" || o.Kind == "deployment.state" && analyze.ReplicaFailure(o) != nil
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	// Who is short of pods now. A FailedCreate event stays in the window after
	// the pods were created.
	short := map[string]bool{}
	for _, o := range in.Observations {
		have, counted := analyze.PayloadInt64(o.Payload, "replicas")
		switch o.Kind {
		case "workload.state":
			want, _ := analyze.PayloadInt64(o.Payload, "desired_replicas")
			short[o.Resource.String()] = counted && have < want
		case "job.state":
			active, _ := analyze.PayloadInt64(o.Payload, "active")
			succeeded, _ := analyze.PayloadInt64(o.Payload, "succeeded")
			short[o.Resource.String()] = active == 0 && succeeded == 0 && o.Payload["failed_condition"] != true
		}
	}
	for _, o := range in.Observations {
		var msg string
		var have, want int64
		cond := analyze.ReplicaFailure(o)
		switch {
		case o.Kind == "deployment.state" && cond != nil:
			msg, _ = cond["message"].(string)
			have, _ = analyze.PayloadInt64(o.Payload, "replicas")
			want, _ = analyze.PayloadInt64(o.Payload, "desired_replicas")
		case o.Kind == "event.recorded" && a.Supports(o) && short[o.Resource.String()]:
			msg, _ = o.Payload["message"].(string)
		default:
			continue
		}
		// One finding per workload: several events carry the same reason.
		id := "createblocked." + o.Resource.Name
		if seen(findings, id) {
			continue
		}
		claim := fmt.Sprintf("Pods of %s cannot be created: %s", o.Resource, why(msg))
		c := analyze.NewCase("createblocked", o.Resource.Name)
		c.For("refused", "the API server refuses to create the pods", score.WeightDecisive)
		if msg != "" {
			c.For("message", "message: "+analyze.Short(strings.TrimSpace(msg), 200), score.WeightCorroborating)
		}
		if want > 0 && have < want {
			c.For("replicas", fmt.Sprintf("%d of %d pods exist", have, want), score.WeightContextual)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatCreateBlocked))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: id, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Pods cannot be created", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

func seen(fs []model.Finding, id string) bool {
	for _, f := range fs {
		if f.ID == id {
			return true
		}
	}
	return false
}

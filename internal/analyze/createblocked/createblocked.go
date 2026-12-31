// Package createblocked finds workloads whose pods are refused by the API
// server: a quota, a policy, a webhook or a missing service account. There is
// no pod to look at, so everything that reads pods sees nothing wrong.
package createblocked

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/analyze/webhook"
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
	quotaRE   = regexp.MustCompile(`exceeded quota: ([^,]+), requested: (.+?), used: (.+?), limited: (.+)$`)
	policyRE  = regexp.MustCompile(`violates PodSecurity "([^"]+)"`)
	deniedRE  = regexp.MustCompile(`admission webhook "([^"]+)" denied the request`)
	admitRE   = regexp.MustCompile(`ValidatingAdmissionPolicy '([^']+)' with binding '[^']+' denied request: (.+)$`)
	callingRE = regexp.MustCompile(`failed calling webhook "([^"]+)"`)
	accountRE = regexp.MustCompile(`serviceaccount "([^"]+)" not found`)
	limitsRE  = regexp.MustCompile(`(?:maximum|minimum) [\w./-]+ usage per (?:Container|Pod) is [^\s,.\]]+(?:, but (?:limit|request) is [^\s,\]]+|\.\s+No (?:limit|request) is specified)?|` +
		`[\w./-]+ max limit to request ratio per (?:Container|Pod) is [^\s,]+, but (?:provided ratio is [\d.]+|no request is specified or request is 0)`)
	unsetRE    = regexp.MustCompile(`\.\s+No `)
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
	if g := limitsRE.FindAllString(msg, -1); g != nil {
		return "the pod is outside the LimitRange of the namespace: " + unsetRE.ReplaceAllString(strings.Join(g, " and "), ", and no ")
	}
	return "the API server refuses them"
}

var askedRE = regexp.MustCompile(`(limits|requests)\.(memory|cpu|ephemeral-storage)=|(?:maximum|minimum) (cpu|memory|ephemeral-storage) usage per (?:Container|Pod) is [^,.]+(?:, but (limit|request))?`)

// defaulted names the limit or request in a refusal that the workload does not set
// itself. A LimitRange or a webhook put it into the pod.
func defaulted(o model.Observation, msg string) string {
	unset := analyze.PayloadStrings(o.Payload, "unset_resources")
	if g := quotaRE.FindStringSubmatch(msg); g != nil {
		msg = g[2] + "=" // only what the pod asked for
	}
	for _, m := range askedRE.FindAllStringSubmatch(msg, -1) {
		field := m[2] + " " + strings.TrimSuffix(m[1], "s")
		if m[3] != "" {
			field = m[3] + " " + m[4]
		}
		if slices.Contains(unset, field) {
			return field
		}
	}
	return ""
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
		reason, hook, factID := why(msg), webhook.Problem{}, ""
		if g := callingRE.FindStringSubmatch(msg); g != nil {
			if hook, factID = blamed(in.Observations, g[1]); factID != "" {
				reason += ": " + hook.Why
			} else if s := fromMessage(msg); s != "" {
				reason += ": " + s
			}
		}
		if unset := defaulted(o, msg); unset != "" {
			reason += ", and the workload sets no " + unset + ", so the number comes from a default"
		}
		claim := fmt.Sprintf("Pods of %s cannot be created: %s", o.Resource, reason)
		c := analyze.NewCase("createblocked", o.Resource.Name)
		c.For("refused", "the API server refuses to create the pods", score.WeightDecisive)
		if msg != "" {
			c.For("message", "message: "+analyze.Message(msg), score.WeightCorroborating)
		}
		if want > 0 && have < want {
			c.For("replicas", fmt.Sprintf("%d of %d pods exist", have, want), score.WeightContextual)
		}
		if factID != "" {
			c.From(factID)
			c.For("webhook", fmt.Sprintf("webhook %s is in %s/%s, and %s", hook.Name, hook.Config.Kind, hook.Config.Name, hook.Why), score.WeightCorroborating)
			c.For("matches", "it matches "+hook.Blocks, score.WeightContextual)
			if hook.OwnPods {
				c.For("ownpods", "it also blocks the pods of its own Service", score.WeightContextual)
			}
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

// blamed finds the facts about the webhook that a message names.
func blamed(obs []model.Observation, name string) (webhook.Problem, string) {
	for _, o := range obs {
		if p, ok := webhook.Read(o); ok && p.Name == name && p.Fails {
			return p, o.ID
		}
	}
	return webhook.Problem{}, ""
}

var hookURLRE = regexp.MustCompile(`https://([a-z0-9-]+)\.([a-z0-9-]+)\.svc[:/]`)

// fromMessage is what the message of the API server says about the webhook. It is
// used when the configuration could not be read, or shows nothing wrong now.
func fromMessage(msg string) string {
	at := "its Service"
	if g := hookURLRE.FindStringSubmatch(msg); g != nil {
		at += " " + g[2] + "/" + g[1]
	}
	switch {
	case strings.Contains(msg, "no endpoints available"):
		return at + " had no ready endpoints"
	case strings.Contains(msg, "certificate has expired"):
		return "the certificate of " + at + " expired"
	case strings.Contains(msg, "x509:"), strings.Contains(msg, "tls:"):
		return "the API server does not trust the certificate of " + at
	case strings.Contains(msg, "connection refused"):
		return at + " refused the connection"
	case strings.Contains(msg, "deadline exceeded"), strings.Contains(msg, "timeout"):
		return at + " did not answer in time"
	case strings.Contains(msg, "service") && strings.Contains(msg, "not found"):
		return at + " does not exist"
	}
	return ""
}

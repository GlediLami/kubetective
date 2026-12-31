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
	"time"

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
		from := ""
		if later, ok := newest(in.Observations, o, cond, msg); ok {
			msg, _ = later.Payload["message"].(string)
			from = later.ID
		}
		reason, hook, factID := why(msg), webhook.Problem{}, ""
		if g := callingRE.FindStringSubmatch(msg); g != nil {
			if hook, factID = blamed(in.Observations, g[1]); factID != "" {
				reason += ": " + hook.Why
			} else if s := fromMessage(msg, configOf(in.Observations, g[1])); s != "" {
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
			if from != "" {
				c.From(from)
			}
			c.For("message", "message: "+analyze.Message(msg), score.WeightCorroborating)
			c.From()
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

// newest is the last answer of the webhook that msg names. The condition of a Deployment
// keeps its first message, and every other failure has an event of its own.
func newest(obs []model.Observation, o model.Observation, cond map[string]any, msg string) (model.Observation, bool) {
	name := hookOf(msg)
	if name == "" {
		return model.Observation{}, false
	}
	at := o.Timestamp
	if cond != nil {
		since, _ := cond["since"].(string)
		at, _ = time.Parse(time.RFC3339, since)
	}
	var last model.Observation
	for _, e := range obs {
		text, _ := e.Payload["message"].(string)
		if e.Kind == "event.recorded" && e.Payload["reason"] == "FailedCreate" && madeBy(e.Resource, o.Resource) && hookOf(text) == name && !e.Timestamp.Before(at) {
			last, at = e, e.Timestamp
		}
	}
	return last, last.ID != "" && last.ID != o.ID
}

func hookOf(msg string) string {
	for _, re := range []*regexp.Regexp{callingRE, deniedRE} {
		if g := re.FindStringSubmatch(msg); g != nil {
			return g[1]
		}
	}
	return ""
}

// madeBy reports the workload itself, or a ReplicaSet of the Deployment: <name>-<hash>.
func madeBy(ref, w model.ResourceRef) bool {
	if ref == w {
		return true
	}
	i := strings.LastIndex(ref.Name, "-")
	return ref.Kind == "replicaset" && w.Kind == "deployment" && ref.Namespace == w.Namespace && i > 0 && ref.Name[:i] == w.Name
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

// configOf names the configuration of a webhook, or "" when several have one of that name.
func configOf(obs []model.Observation, name string) string {
	out := ""
	for _, o := range obs {
		if o.Kind != "webhook.state" || o.Payload["webhook"] != name {
			continue
		}
		ref := o.Resource.Kind + "/" + o.Resource.Name
		if out != "" && out != ref {
			return ""
		}
		out = ref
	}
	return out
}

var otherNameRE = regexp.MustCompile(`x509: certificate is (?:valid for .+, not|not valid for any names, but wanted to match) ([\w.*-]+)`)

var hookURLRE = regexp.MustCompile(`https://([a-z0-9-]+)\.([a-z0-9-]+)\.svc[:/]`)

// fromMessage is what the message of the API server says about the webhook. It is
// used when the configuration could not be read, or shows nothing wrong now.
func fromMessage(msg, config string) string {
	at := "its Service"
	if g := hookURLRE.FindStringSubmatch(msg); g != nil {
		at += " " + g[2] + "/" + g[1]
	}
	switch {
	case strings.Contains(msg, "no endpoints available"):
		return at + " had no ready endpoints"
	case strings.Contains(msg, "certificate has expired"):
		if strings.Contains(msg, " is before ") {
			return "the certificate of " + at + " is not valid yet"
		}
		return "the certificate of " + at + " expired"
	case otherNameRE.MatchString(msg):
		return "the certificate of " + at + " is not made for the name " + otherNameRE.FindStringSubmatch(msg)[1]
	case strings.Contains(msg, "x509:"):
		s := "the API server does not trust the certificate of " + at
		if config != "" && strings.Contains(msg, "unknown authority") {
			s += ", because the caBundle in " + config + " does not fit it"
		}
		return s
	case strings.Contains(msg, "tls:"):
		return "the TLS connection to " + at + " fails"
	case strings.Contains(msg, "connection refused"):
		return at + " refused the connection"
	case strings.Contains(msg, "deadline exceeded"), strings.Contains(msg, "timeout"):
		return at + " did not answer in time"
	case strings.Contains(msg, "service") && strings.Contains(msg, "not found"):
		return at + " does not exist"
	}
	return ""
}

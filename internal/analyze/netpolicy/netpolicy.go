// Package netpolicy finds workloads that fail because a NetworkPolicy keeps them
// from a service they call, or from the cluster DNS.
package netpolicy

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

func (a *Analyzer) ID() string          { return "netpolicy" }
func (a *Analyzer) Name() string        { return "Network Policy" }
func (a *Analyzer) StatusLabel() string { return "NETPOLICY" }

// Precedence is that of a broken upstream service: it explains a crash loop and
// a failing probe.
func (a *Analyzer) Precedence() int { return 5 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool {
	return (o.Kind == "dependency.state" || o.Kind == "network.dns") && len(analyze.PayloadStrings(o.Payload, "blocked_by")) > 0
}

var (
	// A dropped packet shows as a timeout. "Connection refused" comes from the
	// other side, so it speaks against a policy.
	timeoutRE = regexp.MustCompile(`(?i)time[d ]?-?out|deadline exceeded|unreachable|not responding`)
	lookupRE  = regexp.MustCompile(`(?i)bad address|no such host|name resolution|name or service not known|could not resolve|getaddrinfo|lookup .* (timeout|timed out|i/o)|resolv`)
)

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	failing := analyze.Failing(in.Observations)
	oom := analyze.OOMKilled(in.Observations)
	blocked := analyze.BlockedDependencies(in.Observations)

	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	done := map[string]bool{}
	for _, o := range in.Observations {
		pod := o.Resource.String()
		if !a.Supports(o) || done[pod] || !failing[pod] {
			continue
		}
		done[pod] = true
		c := analyze.NewCase("netpolicy", o.Resource.Name)
		var claim string
		if dns := dnsPolicies(in.Observations, o.Resource); len(dns) > 0 && (len(blocked[pod]) == 0 || said(in.Observations, o.Resource, lookupRE) != "") {
			p := strings.Join(dns, ", ")
			claim = fmt.Sprintf("NetworkPolicy %s keeps this pod from the cluster DNS (port 53), so it cannot resolve names", p)
			c.For("dns", fmt.Sprintf("policy %s selects the pod and has no egress rule for DNS", p), score.WeightPrimary)
			if line := said(in.Observations, o.Resource, lookupRE); line != "" {
				c.For("log", "log: "+line, score.WeightStrong)
			}
		} else {
			b := strongest(blocked[pod])
			p := strings.Join(b.Policies, ", ")
			claim = fmt.Sprintf("NetworkPolicy %s blocks the connection to service %s, which this workload needs", p, b.Service)
			side := "has no ingress rule that lets this pod in"
			if b.Direction == "egress" {
				side = "has no egress rule for it"
			}
			c.For("policy", fmt.Sprintf("policy %s %s (service %s)", p, side, b.Service), score.WeightPrimary)
			if b.ViaKind == "probe" || b.ViaKind == "init" {
				c.For("calls", fmt.Sprintf("this pod waits for service %s (%s)", b.Service, b.Via), score.WeightStrong)
			} else {
				c.For("calls", fmt.Sprintf("this pod is configured to call service %s (%s)", b.Service, b.Via), score.WeightSupporting)
			}
			if line := said(in.Observations, o.Resource, timeoutRE); line != "" {
				c.For("log", "a dropped connection shows as a timeout: "+line, score.WeightCorroborating)
			} else if line := otherError(in.Observations, o.Resource); line != "" {
				c.Against("log", "the log shows a different error: "+line, score.WeightCorroborating)
			}
		}
		if oom[pod] {
			c.Against("oom", "OOMKilled present (this pod has a problem of its own)", score.WeightCorroborating)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatNetPolicy))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "netpolicy." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "A NetworkPolicy blocks this workload", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

func dnsPolicies(obs []model.Observation, pod model.ResourceRef) []string {
	for _, o := range obs {
		if o.Kind == "network.dns" && o.Resource == pod {
			return analyze.PayloadStrings(o.Payload, "blocked_by")
		}
	}
	return nil
}

// otherError returns the error line of the pod's log. A dropped connection never
// ends in "connection refused".
func otherError(obs []model.Observation, pod model.ResourceRef) string {
	for _, o := range obs {
		if o.Resource == pod && o.Kind == "log.snippet" {
			if l, ok := analyze.ErrorLine(o); ok {
				return analyze.CleanLine(l)
			}
		}
	}
	return ""
}

// said returns the last line of the pod's log or probe messages that matches.
func said(obs []model.Observation, pod model.ResourceRef, re *regexp.Regexp) string {
	found := ""
	for _, o := range obs {
		if o.Resource != pod {
			continue
		}
		switch o.Kind {
		case "log.snippet":
			for _, l := range analyze.PayloadStrings(o.Payload, "lines") {
				if re.MatchString(l) {
					found = l
				}
			}
		case "event.recorded":
			if m, _ := o.Payload["message"].(string); found == "" && o.Payload["reason"] == "Unhealthy" && re.MatchString(m) {
				found = m
			}
		}
	}
	return analyze.CleanLine(found)
}

// strongest prefers a service the pod waits for. The first one wins a tie, and
// the collector emits them sorted by name.
func strongest(bs []analyze.Blocked) analyze.Blocked {
	for _, b := range bs {
		if b.ViaKind == "probe" || b.ViaKind == "init" {
			return b
		}
	}
	return bs[0]
}

// Package unreached finds pods that run and do not get ready, because a call of theirs
// fails. The probe only says that they are not ready. The log says why.
package unreached

import (
	"context"
	"fmt"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "unreached" }
func (a *Analyzer) Name() string        { return "Failed Call in the Log" }
func (a *Analyzer) StatusLabel() string { return "" }
func (a *Analyzer) Precedence() int     { return 0 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return o.Kind == "log.snippet" }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	obs := in.Observations
	calls := analyze.UnreachedCalls(obs)
	crashed := crashing(obs)
	dead, blocked, ports, noDNS := analyze.DeadDependencies(obs), analyze.BlockedDependencies(obs), analyze.WrongPorts(obs), analyze.DNSBlocked(obs)
	dns, oom := analyze.DNSState(obs), analyze.OOMKilled(obs)
	hostDNS := analyze.HostDNSes(obs)
	probes, ages := map[string]bool{}, map[string]int64{}
	for _, o := range obs {
		if reason, _ := o.Payload["reason"].(string); o.Kind == "event.recorded" && reason == "Unhealthy" {
			probes[o.Resource.String()] = true
		}
	}
	for _, o := range obs {
		if n, ok := analyze.PayloadInt64(o.Payload, "age_seconds"); ok && o.Kind == "pod.state" {
			ages[o.Resource.String()] = n
		}
	}
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, o := range obs {
		key := o.Resource.String()
		u, ok := calls[key]
		_, wrong := ports[key]
		// Other rules know more about a service that is down, a policy and the DNS.
		if !ok || u.Fact != o.ID || crashed[key] || oom[key] || wrong || len(dead[key]) > 0 || len(blocked[key]) > 0 || noDNS[key] != "" || hostDNS[key].Service != "" || u.Lookup && dns.Down {
			continue
		}
		claim := fmt.Sprintf("%s is not ready, and its log names a connection that fails", o.Resource)
		noLog := claim
		switch {
		case u.Lookup && u.Target != "":
			claim = fmt.Sprintf("%s is not ready, and its log says that the name %s cannot be resolved", o.Resource, u.Target)
		case u.Target != "":
			claim += ": " + u.Target
		}
		if u.Outside() && !u.Lookup {
			claim += " (outside of the cluster)"
		}
		if l, ok := analyze.RefusedLogin(obs, o.Resource); ok {
			side := "the other side"
			if l.Service != "" {
				side = "service " + l.Service
			}
			claim = fmt.Sprintf("%s is not ready, because %s refuses its password", o.Resource, side)
			noLog = claim
		}
		c := analyze.NewCase("unreached", o.Resource.Name)
		c.For("call", fmt.Sprintf("log: %q", analyze.CleanLine(u.Line)), score.WeightDecisive)
		c.HasLog()
		if probes[key] {
			c.For("probe", "the readiness probe fails", score.WeightCorroborating)
		} else {
			c.For("broken", "the pod is not ready", score.WeightContextual)
		}
		if n, known := ages[key]; known && n < analyze.StartupGrace {
			c.Against("young", fmt.Sprintf("the pod is only %d seconds old, so it can still get through", n), score.WeightCorroborating)
		}
		h := c.Hypothesis(claim, model.CatUpstream)
		h.ClaimNoLog = noLog
		hypotheses = append(hypotheses, h)
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "unreached." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "The log names a failed call", Description: noLog, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

// crashing are the pods whose process ends. The crash loop quotes the log already.
func crashing(obs []model.Observation) map[string]bool {
	out := map[string]bool{}
	for _, o := range obs {
		reason, _ := o.Payload["reason"].(string)
		if o.Kind == "container.waiting" && reason != "ContainerCreating" && reason != "PodInitializing" || o.Kind == "container.terminated" && reason != "Completed" {
			out[o.Resource.String()] = true
		}
	}
	return out
}

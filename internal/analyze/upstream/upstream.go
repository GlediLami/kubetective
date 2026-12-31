// Package upstream finds workloads that fail because a service they call is
// down. Without it, the frontend is blamed for its backend.
package upstream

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

func (a *Analyzer) ID() string          { return "upstream" }
func (a *Analyzer) Name() string        { return "Upstream Dependency" }
func (a *Analyzer) StatusLabel() string { return "UPSTREAMDOWN" }

// Precedence is above the crash loop and the blocked init container it
// explains, and level with failures that name their own cause.
func (a *Analyzer) Precedence() int { return 5 }

func (a *Analyzer) Supports(o model.Observation) bool {
	return o.Kind == "dependency.state" || (o.Kind == "event.recorded" && o.Payload["reason"] == "Unhealthy")
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	dead := analyze.DeadDependencies(in.Observations)
	failing := analyze.Failing(in.Observations)
	oom := analyze.OOMKilled(in.Observations)

	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	neverRan := map[string]bool{}
	for _, o := range in.Observations {
		if o.Kind == "container.waiting" && analyze.NeverRan(fmt.Sprint(o.Payload["reason"])) {
			neverRan[o.Resource.String()] = true
		}
	}
	done := map[string]bool{}
	calls := analyze.UnansweredProbeCalls(in.Observations)
	ports := analyze.WrongPorts(in.Observations)
	for _, o := range in.Observations {
		// A probe can ask an address that is no Service in this namespace.
		// What is behind it is unknown, so the score stays low.
		if call, ok := calls[o.Resource.String()]; ok && call.Last.ID == o.ID && !oom[o.Resource.String()] {
			host := call.Host
			if host == "" {
				host = "another address"
			}
			claim := fmt.Sprintf("Upstream dependency: the probe asks %s and gets no answer. What is behind it was not recorded", host)
			c := analyze.NewCase("upstream", o.Resource.Name)
			c.For("noanswer", fmt.Sprintf("the probe command asks %s and times out (×%d)", host, call.Events), score.WeightPrimary)
			hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatUpstream))
			evidence = append(evidence, c.Evidence()...)
			findings = append(findings, model.Finding{ID: "upstream." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh,
				Title: "The probe waits for something else", Description: claim, Timestamp: o.Timestamp})
			continue
		}
		key := o.Resource.String()
		if w, ok := ports[key]; ok && o.Kind == "dependency.state" && !done[key] && failing[key] && len(dead[key]) == 0 {
			done[key] = true
			have := strings.Join(w.Ports, ", ")
			claim := fmt.Sprintf("Wrong port: this workload calls service %s on port %s, and the service only has port %s", w.Service, w.Port, have)
			c := analyze.NewCase("upstream", o.Resource.Name)
			c.For("port", fmt.Sprintf("service %s has port %s and not %s", w.Service, have, w.Port), score.WeightDecisive)
			weight := score.WeightSupporting
			if w.ViaKind == "probe" || w.ViaKind == "init" {
				weight = score.WeightStrong
			}
			c.For("portcall", fmt.Sprintf("this pod calls service %s on port %s (%s)", w.Service, w.Port, w.Via), weight)
			hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatUpstream))
			evidence = append(evidence, c.Evidence()...)
			findings = append(findings, model.Finding{ID: "upstream." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh,
				Title: "A service is called on a port it does not have", Description: claim, Timestamp: o.Timestamp})
			continue
		}
		if o.Kind != "dependency.state" || done[key] || !failing[key] || len(dead[key]) == 0 {
			continue
		}
		done[key] = true
		d := strongest(dead[key])
		claim := Claim(d)

		c := analyze.NewCase("upstream", o.Resource.Name)
		if d.Exists {
			c.For("endpoints", fmt.Sprintf("service %s has no ready endpoints (0 of %d)", d.Service, d.Total), score.WeightPrimary)
		} else {
			c.For("endpoints", fmt.Sprintf("service %s does not exist", d.Service), score.WeightPrimary)
		}
		if named(d) {
			c.For("calls", fmt.Sprintf("this pod waits for it (%s)", d.Via), score.WeightStrong)
		} else {
			c.For("calls", fmt.Sprintf("this pod is configured to call it (%s)", d.Via), score.WeightSupporting)
		}
		if d.FailingPod != "" {
			c.For("behind", fmt.Sprintf("pod %s behind it is failing (%s)", d.FailingPod, d.FailingReason), score.WeightCorroborating)
		}
		if d.ScaledToZero != "" {
			c.For("scaled", fmt.Sprintf("%s behind service %s is scaled to 0", d.ScaledToZero, d.Service), score.WeightCorroborating)
		}
		if d.OnPurpose != "" {
			c.For(analyze.ZeroKey(d.Idle), d.OnPurpose, score.WeightContextual)
		}
		if d.RootService != "" {
			c.For("root", fmt.Sprintf("%s in turn waits for service %s, which is also down", d.Service, d.RootService), score.WeightContextual)
		}
		if d.ViaKind != "init" && neverRan[key] {
			c.Against("neverran", "the container never started, so it did not call the service", score.WeightCorroborating)
		}
		if oom[key] {
			c.Against("oom", "OOMKilled present (this pod has a problem of its own)", score.WeightCorroborating)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatUpstream))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{
			ID:          "upstream." + o.Resource.Name,
			Analyzer:    a.ID(),
			Severity:    model.SevHigh,
			Title:       "A service this workload calls is down",
			Description: claim,
			Timestamp:   o.Timestamp,
		})
	}
	return findings, hypotheses, evidence, nil
}

// named reports a dependency that the pod surely waits for, and not only has in a setting.
func named(d analyze.Dependency) bool {
	return d.ViaKind == "probe" || d.ViaKind == "init" || d.ViaKind == "log"
}

// strongest picks the dependency with the most evidence. The first one wins a
// tie, and the collector emits them sorted by name.
func strongest(ds []analyze.Dependency) analyze.Dependency {
	rank := func(d analyze.Dependency) int {
		n := 0
		if named(d) {
			n += 2
		}
		if d.FailingPod != "" || d.ScaledToZero != "" {
			n++
		}
		return n
	}
	best := ds[0]
	for _, d := range ds[1:] {
		if rank(d) > rank(best) {
			best = d
		}
	}
	return best
}

// Claim states which service is down and what is wrong behind it.
func Claim(d analyze.Dependency) string {
	if !d.Exists {
		s := fmt.Sprintf("Upstream dependency: service %s does not exist, and this workload needs it", d.Service)
		if len(d.Similar) > 0 {
			s += ". A similar name exists: " + strings.Join(d.Similar, ", ")
		}
		return s
	}
	s := fmt.Sprintf("Upstream dependency: service %s has no ready endpoints", d.Service)
	if d.ScaledToZero != "" {
		s += fmt.Sprintf(", because %s is scaled to 0", d.ScaledToZero)
		if d.OnPurpose != "" {
			s += ". " + d.OnPurpose
		}
		return s
	}
	if d.RootService != "" {
		return s + fmt.Sprintf(", because it waits for service %s, which is also down", d.RootService)
	}
	if d.FailingPod != "" {
		return s + fmt.Sprintf(" (pod %s: %s)", d.FailingPod, d.FailingReason)
	}
	return s
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

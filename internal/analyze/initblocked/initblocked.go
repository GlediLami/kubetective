// Package initblocked finds pods held back by an init container that runs and
// never finishes. Nothing crashes and no warning event is written, so the only
// evidence is a step that should be over and is not.
package initblocked

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

// stuckAfter is how long an init container may run before it counts as blocked.
const stuckAfter = 2 * time.Minute

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "initblocked" }
func (a *Analyzer) Name() string        { return "Blocked Init Container" }
func (a *Analyzer) StatusLabel() string { return "INITBLOCKED" }

// Precedence sits with a crash loop: it explains why the pod is Pending.
func (a *Analyzer) Precedence() int { return 4 }

func (a *Analyzer) Supports(o model.Observation) bool {
	switch o.Kind {
	case "container.running":
		return o.Payload["init"] == true && o.Payload["sidecar"] != true
	case "container.waiting":
		return o.Payload["reason"] == "PodInitializing"
	}
	return false
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	type pod struct {
		ref       model.ResourceRef
		ts        time.Time
		pending   bool // a main container waits for initialisation
		container string
		running   time.Duration
		measured  bool
		sawInit   bool // the recording knows which containers are init containers
		broken    bool // another analyzer has a concrete failure to report
		lastLine  string
	}
	pods := map[string]*pod{}
	var order []string
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		key := o.Resource.String()
		if pods[key] == nil {
			pods[key] = &pod{ref: o.Resource, ts: o.Timestamp}
			order = append(order, key)
		}
		p := pods[key]
		if o.Kind == "container.waiting" {
			if o.Payload["init"] != true {
				p.pending = true
			}
			continue
		}
		p.container, _ = o.Payload["container"].(string)
		p.ts = o.Timestamp
		if s, ok := analyze.PayloadInt64(o.Payload, "running_seconds"); ok {
			p.running, p.measured = time.Duration(s)*time.Second, true
		}
	}
	for _, o := range in.Observations {
		p := pods[o.Resource.String()]
		if p == nil {
			continue
		}
		if o.Payload["init"] == true {
			p.sawInit = true
		}
		reason, _ := o.Payload["reason"].(string)
		switch o.Kind {
		case "container.waiting":
			switch reason {
			case "", "Pending", "PodInitializing", "ContainerCreating":
			default:
				p.broken = true
			}
		case "container.terminated":
			p.broken = p.broken || reason != "Completed"
		case "event.recorded":
			p.broken = p.broken || reason == "FailedMount"
		case "log.snippet":
			if c, _ := o.Payload["container"].(string); c != "" && c == p.container {
				p.lastLine = analyze.LastLine(o)
			}
		}
	}

	dead := analyze.DeadDependencies(in.Observations)
	noDNS, hostDNS := analyze.DNSBlocked(in.Observations), analyze.HostDNSes(in.Observations)
	blocked := analyze.BlockedDependencies(in.Observations)
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, key := range order {
		p := pods[key]
		if p.broken || !p.pending {
			continue
		}
		if p.sawInit && (p.container == "" || (p.measured && p.running < stuckAfter)) {
			continue // still inside a normal startup
		}
		who := "an init container"
		if p.container != "" {
			who = "init container " + p.container
		}
		claim := fmt.Sprintf("Blocked start: %s has not finished, so the pod cannot start", who)

		c := analyze.NewCase("initblocked", p.ref.Name)
		c.For("pending", "main container waits in PodInitializing", score.WeightSupporting)
		if p.measured {
			c.For("running", fmt.Sprintf("%s has been running for %s", who, p.running.Round(time.Second)), score.WeightPrimary)
		} else {
			// Without a duration this could be a pod that started a second
			// ago. Say so by scoring low.
			c.Missing("duration")
		}
		if p.lastLine != "" {
			c.For("log", fmt.Sprintf("its last log line: %q", p.lastLine), score.WeightContextual)
			c.HasLog()
		}
		if d := dead[key]; len(d) > 0 {
			c.Against("upstream", fmt.Sprintf("service %s, which this pod waits for, is down", d[0].Service), score.WeightCorroborating)
		}
		if d, ok := hostDNS[key]; ok {
			c.Against("hostdns", "the pod asks the DNS of its node, which does not know service "+d.Service, score.WeightCorroborating)
		}
		if p := noDNS[key]; p != "" {
			c.Against("dnspolicy", "NetworkPolicy "+p+" keeps this pod from DNS, and a lookup failed", score.WeightCorroborating)
		}
		if b := blocked[key]; len(b) > 0 {
			c.Against("netpolicy", fmt.Sprintf("a NetworkPolicy keeps this pod from service %s", b[0].Service), score.WeightCorroborating)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatInit))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{
			ID:          "initblocked." + p.ref.Name,
			Analyzer:    a.ID(),
			Severity:    model.SevHigh,
			Title:       "Init container has not finished",
			Description: claim,
			Timestamp:   p.ts,
		})
	}
	return findings, hypotheses, evidence, nil
}

func (a *Analyzer) NeedsEvidence(h model.Hypothesis) []analyze.EvidenceRequest {
	if !strings.HasPrefix(h.ID, "initblocked.") {
		return nil
	}
	return []analyze.EvidenceRequest{{
		HypothesisID: h.ID,
		Description:  "logs of the init container that does not finish",
		Collector:    "kubernetes",
		QueryHint:    "logs",
		Cost:         2,
	}}
}

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

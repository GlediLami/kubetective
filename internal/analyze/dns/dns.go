// Package dns implements the DNS-failure analyzer: workloads that crash or
// hang because they cannot resolve names - most commonly because coreDNS /
// kube-dns is down or the sandbox cannot be created (v0.7: the "why" for
// crashloops whose events smell of DNS).
package dns

import (
	"context"
	"fmt"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	weightCoreDNSDown = score.WeightPrimary       // coreDNS / kube-dns deployment unavailable
	weightDNSEvents   = score.WeightStrong        // DNS-flavored events around the workload
	weightSymptom     = score.WeightCorroborating // mechanism: workload failing after DNS errors
	weightOOM         = score.WeightCorroborating // contradiction: an OOMKill explains the crash without DNS
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string   { return "dns" }
func (a *Analyzer) Name() string { return "DNS Failures" }

// This analyzer never claims the incident status card: a contributing cause; the pod's own state owns the card.
func (a *Analyzer) StatusLabel() string { return "" }
func (a *Analyzer) Precedence() int     { return 0 }

// NeedsEvidence: no adaptive requests - the collector always fetches
// coreDNS availability and events.
func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

// Explain renders the finding without an LLM.
func (a *Analyzer) Explain(f model.Finding) string {
	return fmt.Sprintf("%s - %s", f.Title, f.Description)
}

func (a *Analyzer) Supports(o model.Observation) bool {
	if o.Kind == "event.recorded" {
		if analyze.DNSFlavored(o) {
			return true
		}
	}
	// Symptom observations (crash loop) - the analyzer needs them to confirm
	// the workload actually failed.
	if o.Kind == "container.waiting" {
		return o.Payload["reason"] == "CrashLoopBackOff"
	}
	if o.Kind == "container.terminated" {
		r, _ := o.Payload["reason"].(string)
		return r != "OOMKilled" && r != "Completed"
	}
	if o.Kind == "deployment.state" {
		return isCoreDNS(o)
	}
	return false
}

func isCoreDNS(o model.Observation) bool {
	if o.Resource.Namespace != "kube-system" {
		return false
	}
	n := strings.ToLower(o.Resource.Name)
	return n == "coredns" || n == "kube-dns" || strings.Contains(n, "coredns")
}

func reasonOf(o model.Observation) string {
	s, _ := o.Payload["reason"].(string)
	return s
}

func messageOf(o model.Observation) string {
	s, _ := o.Payload["message"].(string)
	return s
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	fs, hs, evs := clusterDNS(in)
	moreF, moreH, moreE := hostDNS(in.Observations)
	return append(fs, moreF...), append(hs, moreH...), append(evs, moreE...), nil
}

// hostDNS finds the pods with hostNetwork whose dnsPolicy is still ClusterFirst. The
// kubelet gives them the resolv.conf of the node then, and no name of the cluster is in it.
func hostDNS(obs []model.Observation) (findings []model.Finding, hypotheses []model.Hypothesis, evidence []model.Evidence) {
	calls, hosts := analyze.UnreachedCalls(obs), analyze.HostDNSes(obs)
	for _, o := range obs {
		d, ok := hosts[o.Resource.String()]
		if !ok || d.Fact != o.ID {
			continue
		}
		claim := fmt.Sprintf("%s uses the network of its node (hostNetwork). With dnsPolicy ClusterFirst it then asks the DNS of the node, which does not know service %s/%s", o.Resource, d.Namespace, d.Service)
		via, _ := o.Payload["via"].(string)
		c := analyze.NewCase("hostdns", o.Resource.Name)
		c.For("network", fmt.Sprintf("service %s exists, and its name cannot be resolved here (%s)", d.Service, via), score.WeightDecisive)
		c.For("broken", "the pod is not ready", score.WeightStrong)
		if u := calls[o.Resource.String()]; u.Lookup {
			c.For("log", fmt.Sprintf("log: %q", analyze.CleanLine(u.Line)), weightDNSEvents)
			c.HasLog()
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatDNS))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "hostdns." + o.Resource.Name, Analyzer: "dns", Severity: model.SevHigh, Title: "The pod does not ask the DNS of the cluster", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence
}

func clusterDNS(in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence) {
	var (
		dnsEvents []model.Observation
		symptom   bool
		coredns   []model.Observation
	)
	for _, o := range in.Observations {
		switch {
		case o.Kind == "event.recorded" && analyze.DNSFlavored(o):
			dnsEvents = append(dnsEvents, o)
		case isCoreDNS(o) && o.Kind == "deployment.state":
			coredns = append(coredns, o)
		case (o.Kind == "container.waiting" && o.Payload["reason"] == "CrashLoopBackOff") ||
			(o.Kind == "container.terminated" && o.Payload["reason"] != "OOMKilled" && o.Payload["reason"] != "Completed"):
			symptom = true
		}
	}
	state := analyze.DNSState(in.Observations)
	lookups := failedLookups(in.Observations)
	if len(dnsEvents) == 0 && len(coredns) == 0 && !state.Down {
		return nil, nil, nil
	}
	// The claim is about the workload whose events we saw; fall back to the
	// first affected resource.
	res := model.ResourceRef{Kind: "pod", Name: "unknown"}
	if len(dnsEvents) > 0 {
		res = dnsEvents[0].Resource
	} else if len(lookups) > 0 {
		res = lookups[0].Pod
	}

	down := state.Down
	for _, o := range coredns {
		if available, ok := analyze.PayloadInt64(o.Payload, "available_replicas"); ok && available == 0 && !(state.Known && !state.Down) {
			down = true
			break
		}
	}

	// coreDNS is observed in almost every cluster. Seen healthy and with no
	// DNS-flavored event, it is not a DNS signal at all: emitting a
	// hypothesis here made "DNS resolution failure (0 DNS errors)" the top
	// cause for healthy workloads and whole namespaces.
	if !down && len(dnsEvents) == 0 {
		return nil, nil, nil
	}

	var evs []model.Evidence
	var terms []score.EvidenceTerm

	if down {
		e := model.Evidence{ID: fmt.Sprintf("dns.%s.coredns", res.Name), Claim: "coreDNS/kube-dns unavailable (0 ready replicas)", Weight: weightCoreDNSDown, Strength: 1.0}
		evs = append(evs, e)
		terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "coreDNS/kube-dns unavailable", Weight: weightCoreDNSDown, Strength: 1.0, Polarity: +1})
	}
	if len(dnsEvents) > 0 {
		e := model.Evidence{ID: fmt.Sprintf("dns.%s.events", res.Name), Claim: "DNS-resolution errors around the workload", Weight: weightDNSEvents, Strength: 1.0}
		evs = append(evs, e)
		terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "DNS-resolution errors observed", Weight: weightDNSEvents, Strength: 1.0, Polarity: +1})
	}
	named := down && len(lookups) > 0
	if named {
		c := analyze.NewCase("dns", res.Name)
		c.For("lookup", fmt.Sprintf("log: %q", analyze.CleanLine(lookups[0].Line)), weightDNSEvents)
		c.HasLog()
		e := c.Evidence()[0]
		evs = append(evs, e)
		terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: fmt.Sprintf("log: %q", analyze.CleanLine(lookups[0].Line)), Weight: weightDNSEvents, Strength: 1.0, Polarity: +1, Log: true})
	}
	if symptom || named {
		e := model.Evidence{ID: fmt.Sprintf("dns.%s.symptom", res.Name), Claim: "mechanism: workload failing after DNS errors", Weight: weightSymptom, Strength: 1.0}
		evs = append(evs, e)
		terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "mechanism: workload failing after DNS errors", Weight: weightSymptom, Strength: 1.0, Polarity: +1})
	}

	oomPresent := false
	for _, o := range in.Observations {
		if o.Kind == "container.terminated" && o.Payload["reason"] == "OOMKilled" {
			oomPresent = true
			break
		}
	}
	// An OOMKilled container did not die of DNS. The events may still be real,
	// but they are no longer the reason the workload is failing.
	if oomPresent {
		e := model.Evidence{
			ID:          fmt.Sprintf("dns.%s.oom", res.Name),
			Claim:       "OOMKilled observed - memory exhaustion explains the failure without DNS",
			Contradicts: []string{},
			Weight:      weightOOM, Strength: 1.0,
		}
		evs = append(evs, e)
		terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "contradicting: OOMKilled present (the crash has a memory explanation)", Weight: weightOOM, Strength: 1.0, Polarity: -1})
	}

	severity := model.SevWarning
	if down && symptom {
		severity = model.SevHigh
	}
	finding := model.Finding{
		ID:          fmt.Sprintf("dns.%s", res.Name),
		Analyzer:    "dns",
		Severity:    severity,
		Title:       "DNS resolution failure",
		Description: fmt.Sprintf("Workload %s cannot resolve names: coreDNS %v, %d DNS-flavored event(s), crash symptom %v", res.Name, map[bool]string{true: "DOWN", false: "up"}[down], len(dnsEvents), symptom),
		Evidence:    evidenceIDs(evs),
	}

	h := model.Hypothesis{
		ID:       fmt.Sprintf("dns.%s", res.Name),
		Claim:    fmt.Sprintf("DNS resolution failure: workload cannot resolve services (coreDNS %s, %d DNS error(s))", map[bool]string{true: "unavailable", false: "up"}[down], len(dnsEvents)),
		Category: model.CatDNS,
		Status:   model.StatusLikely,
		Score:    breakdown(terms),
		Evidence: evidenceIDs(evs),
	}
	if named {
		name := lookups[0].Target
		if name == "" {
			name = "a name"
		}
		h.Claim = fmt.Sprintf("DNS resolution failure: %s cannot resolve %s, and %s", res, name, state.Text(true))
		h.ClaimNoLog = fmt.Sprintf("DNS resolution failure: %s cannot resolve names, and %s", res, state.Text(false))
	}
	return []model.Finding{finding}, []model.Hypothesis{h}, evs
}

// failedLookups are the pods whose log ends with a name that could not be resolved.
func failedLookups(obs []model.Observation) []analyze.Unreached {
	calls, hosts := analyze.UnreachedCalls(obs), analyze.HostDNSes(obs)
	var out []analyze.Unreached
	for _, o := range obs {
		if u, ok := calls[o.Resource.String()]; ok && u.Lookup && o.ID == u.Fact && hosts[o.Resource.String()].Fact == "" {
			out = append(out, u)
		}
	}
	return out
}

func evidenceIDs(evs []model.Evidence) []string {
	ids := make([]string, 0, len(evs))
	for _, e := range evs {
		ids = append(ids, e.ID)
	}
	return ids
}

func breakdown(terms []score.EvidenceTerm) *model.ScoreBreakdown {
	bd := score.Breakdown(model.Hypothesis{}, terms, 0)
	return &bd
}

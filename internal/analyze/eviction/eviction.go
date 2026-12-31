// Package eviction explains pods the kubelet evicted. The eviction message
// says which limit was crossed: the pod's own storage limit, or a resource the
// whole node ran out of.
package eviction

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

func (a *Analyzer) ID() string          { return "eviction" }
func (a *Analyzer) Name() string        { return "Pod Eviction" }
func (a *Analyzer) StatusLabel() string { return "EVICTED" }

// Precedence is above a crash loop and an unbound claim: the kubelet states
// that it killed the pod, and why. Node pressure still outranks it.
func (a *Analyzer) Precedence() int { return 6 }

var (
	emptyDirRE = regexp.MustCompile(`(?i)usage of emptydir volume "([^"]+)" exceeds the limit "([^"]+)"`)
	// Container app exceeded its local ephemeral storage limit "1Gi".
	// Pod ephemeral local storage usage exceeds the total limit of containers 1Gi.
	ephemeralRE = regexp.MustCompile(`(?i)ephemeral (?:local )?storage`)
	nodeLowRE   = regexp.MustCompile(`(?i)node was low on resource: ([a-z0-9-]+)`)
)

func (a *Analyzer) Supports(o model.Observation) bool {
	return (o.Kind == "pod.state" || o.Kind == "event.recorded" || o.Kind == "pods.lost") && o.Payload["reason"] == "Evicted"
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	// Replacements of an evicted pod usually go the same way. Group them by
	// owner, so one incident is one hypothesis.
	owner := map[string]string{}
	for _, o := range in.Observations {
		if o.Kind == "pod.state" {
			if n, _ := o.Payload["owner_name"].(string); n != "" {
				owner[o.Resource.String()] = o.Resource.Namespace + "/" + n
			}
		}
	}
	type group struct {
		first model.ResourceRef
		pods  map[string]bool
		lost  int // pods that are gone
		msg   string
		claim string                       // of msg
		said  map[string]int               // how often each claim fits
		pod   map[string]model.ResourceRef // the first one of each claim
		last  model.Observation
	}
	groups := map[string]*group{}
	var order []string
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		pod := o.Resource.String()
		key := owner[pod]
		if o.Kind == "pods.lost" {
			key = o.Resource.Namespace + "/" + o.Resource.Name
		}
		if key == "" {
			key = pod
		}
		g := groups[key]
		if g == nil {
			g = &group{first: o.Resource, pods: map[string]bool{}, said: map[string]int{}, pod: map[string]model.ResourceRef{}}
			groups[key] = g
			order = append(order, key)
		}
		if l, ok := analyze.LostPods(o); ok {
			g.lost = l.N
		} else {
			g.pods[pod] = true
		}
		if m, _ := o.Payload["message"].(string); strings.TrimSpace(m) != "" {
			m = strings.TrimSpace(m)
			claim, _, _ := explain(m)
			// The pods of a loop can end in more than one way. The most common one counts.
			if g.said[claim]++; g.said[claim] >= g.said[g.claim] {
				g.msg, g.claim = m, claim
			}
			if _, ok := g.pod[claim]; !ok {
				g.pod[claim] = o.Resource
			}
		}
		if o.Timestamp.After(g.last.Timestamp) {
			g.last = o
		}
	}

	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, key := range order {
		g := groups[key]
		if p, ok := g.pod[g.claim]; ok {
			g.first = p
		}
		claim, cat, named := explain(g.msg)
		if strings.HasSuffix(claim, ownLimit) {
			claim += analyze.InjectedNote(in.Observations, g.first, containerOf(g.msg), "ephemeral-storage limit")
		}

		c := analyze.NewCase("eviction", g.first.Name)
		c.For("evicted", "kubelet evicted the pod", score.WeightPrimary)
		if named {
			c.For("limit", "eviction message: "+g.msg, score.WeightCorroborating)
		} else {
			c.Missing("limit")
		}
		if n := max(len(g.pods), g.lost); n > 1 {
			c.For("repeats", fmt.Sprintf("%d pods of this workload evicted", n), score.WeightContextual)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, cat))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{
			ID:          "eviction." + g.first.Name,
			Analyzer:    a.ID(),
			Severity:    model.SevHigh,
			Title:       "Pod evicted",
			Description: claim,
			Timestamp:   g.last.Timestamp,
		})
	}
	return findings, hypotheses, evidence, nil
}

// ownLimit is the claim about the limit in the pod spec, which can come from elsewhere.
const ownLimit = "the pod used more ephemeral storage than its limit and was evicted"

var containerRE = regexp.MustCompile(`^Container (\S+) exceeded`)

func containerOf(msg string) string {
	if m := containerRE.FindStringSubmatch(msg); m != nil {
		return m[1]
	}
	return ""
}

// explain turns the kubelet's message into a claim. named is false when the
// message does not say what ran out.
func explain(msg string) (claim string, cat model.HypothesisCategory, named bool) {
	if g := emptyDirRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("Storage limit exceeded: the pod wrote more than %s to emptyDir volume %q and was evicted", g[2], g[1]), model.CatStorage, true
	}
	if g := nodeLowRE.FindStringSubmatch(msg); g != nil {
		claim := fmt.Sprintf("Node ran out of %s and evicted the pod", g[1])
		quote, big := analyze.BigConsumer(msg)
		if big {
			claim += analyze.UsedTooMuch
		}
		if quote != "" {
			claim += fmt.Sprintf(". The kubelet says: %q", quote)
		}
		return claim, model.CatNode, true
	}
	if ephemeralRE.MatchString(msg) {
		return "Storage limit exceeded: " + ownLimit, model.CatStorage, true
	}
	return "The kubelet evicted the pod", model.CatStorage, false
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

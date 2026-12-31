// Package missingref finds pods that cannot start because a Secret, a
// ConfigMap or a key inside one does not exist. The kubelet names the missing
// object in its event or in the container's waiting message, so nothing here
// needs permission to read Secrets.
package missingref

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

func (a *Analyzer) ID() string          { return "missingref" }
func (a *Analyzer) Name() string        { return "Missing Secret or ConfigMap" }
func (a *Analyzer) StatusLabel() string { return "MISSINGCONFIG" }

// Precedence is that of an image pull failure: both stop the container before
// it starts, and both name the object that is wrong.
func (a *Analyzer) Precedence() int { return 5 }

var (
	// secret "x" not found, configmap "x" not found,
	// configmaps "x" not found
	objectRE = regexp.MustCompile(`(?i)\b(secret|configmap)s?\s+"([^"]+)"\s+not found`)
	// couldn't find key password in Secret prod/db
	keyRE = regexp.MustCompile(`(?i)couldn't find key (\S+) in (secret|configmap) (?:\S+/)?([^\s/]+)`)
	// references non-existent secret key: tls.key
	refKeyRE = regexp.MustCompile(`(?i)references non-existent (secret|config) key: (\S+)`)
)

type missing struct {
	kind string // Secret | ConfigMap
	name string
	key  string
}

func (m missing) String() string {
	switch {
	case m.key != "" && m.name != "":
		return fmt.Sprintf("key %q in %s %q", m.key, m.kind, m.name)
	case m.key != "":
		return fmt.Sprintf("key %q in a mounted %s", m.key, m.kind)
	}
	return fmt.Sprintf("%s %q", m.kind, m.name)
}

func parse(msg string) (missing, bool) {
	if g := keyRE.FindStringSubmatch(msg); g != nil {
		return missing{kind: kindName(g[2]), name: strings.Trim(g[3], `".,`), key: g[1]}, true
	}
	if g := objectRE.FindStringSubmatch(msg); g != nil {
		return missing{kind: kindName(g[1]), name: g[2]}, true
	}
	if g := refKeyRE.FindStringSubmatch(msg); g != nil {
		return missing{kind: kindName(g[1]), key: g[2]}, true
	}
	return missing{}, false
}

func kindName(s string) string {
	if strings.EqualFold(s, "secret") {
		return "Secret"
	}
	return "ConfigMap"
}

func (a *Analyzer) Supports(o model.Observation) bool {
	msg, _ := o.Payload["message"].(string)
	reason, _ := o.Payload["reason"].(string)
	switch o.Kind {
	case "event.recorded":
		if reason != "FailedMount" && reason != "Failed" {
			return false
		}
	case "container.waiting":
		if reason != "CreateContainerConfigError" {
			return false
		}
	default:
		return false
	}
	_, ok := parse(msg)
	return ok
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	type group struct {
		what    missing
		last    model.Observation
		event   bool
		waiting bool
		repeats int64
	}
	groups := map[string]*group{}
	var order []string
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		msg, _ := o.Payload["message"].(string)
		what, _ := parse(msg)
		key := o.Resource.String()
		g := groups[key]
		if g == nil {
			g = &group{what: what}
			groups[key] = g
			order = append(order, key)
		}
		// A pod can wait for one object after the other. The state of the container is
		// what it waits for now, and of two events the later one.
		if now := o.Kind == "container.waiting"; now || !g.waiting && !o.Timestamp.Before(g.last.Timestamp) {
			g.what, g.last = what, o
		}
		if o.Kind == "event.recorded" {
			g.event = true
			if n, ok := analyze.PayloadInt64(o.Payload, "count"); ok {
				g.repeats += n
			}
		} else {
			g.waiting = true
		}
	}
	// An event stays in the window after the object was created and the pod
	// came up. Only a pod that still has not started is broken now.
	started := map[string]bool{}
	for _, o := range in.Observations {
		if o.Kind == "pod.state" && o.Payload["phase"] == "Running" {
			started[o.Resource.String()] = true
		}
	}
	for _, o := range in.Observations {
		if g := groups[o.Resource.String()]; g != nil && o.Kind == "container.waiting" {
			g.waiting = true
			delete(started, o.Resource.String())
		}
	}

	custom := analyze.WaitsForCustom(in.Observations)
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, key := range order {
		if started[key] {
			continue
		}
		g := groups[key]
		res := g.last.Resource
		claim := fmt.Sprintf("Missing %s: the pod references it and cannot start without it", g.what)

		c := analyze.NewCase("missingref", res.Name)
		c.For("named", fmt.Sprintf("kubelet: %s not found", g.what), score.WeightPrimary)
		if g.waiting {
			c.For("waiting", "container has not started", score.WeightCorroborating)
		}
		if g.repeats > 2 {
			c.For("repeats", fmt.Sprintf("still failing after %d attempts", g.repeats), score.WeightContextual)
		}
		if r, ok := custom[key]; ok && r.Missing && r.Link == g.what.name {
			c.Against("custom", fmt.Sprintf("%s should provide it and is not ready", r.Name()), score.WeightStrong)
		}
		cat := model.CatMissingSecret
		if g.what.kind == "ConfigMap" {
			cat = model.CatMissingConfig
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, cat))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{
			ID:          "missingref." + res.Name,
			Analyzer:    a.ID(),
			Severity:    model.SevHigh,
			Title:       "Missing " + g.what.kind,
			Description: claim,
			Timestamp:   g.last.Timestamp,
		})
	}
	return findings, hypotheses, evidence, nil
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

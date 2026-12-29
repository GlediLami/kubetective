// Package volumeattach finds pods that wait for a volume the node cannot
// attach or mount.
package volumeattach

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

func (a *Analyzer) ID() string          { return "volumeattach" }
func (a *Analyzer) Name() string        { return "Volume Attach Failure" }
func (a *Analyzer) StatusLabel() string { return "VOLUMEATTACH" }

// Precedence: like a failed image pull, it explains why the pod is Pending.
func (a *Analyzer) Precedence() int { return 5 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

var (
	multiRE   = regexp.MustCompile(`Multi-Attach error for volume "([^"]+)"`)
	missingRE = regexp.MustCompile(`(?i)(secret|configmap)s? "[^"]+" not found|references non-existent (secret|config) key`)
	waitRE    = regexp.MustCompile(`(?i)unmounted volumes=\[([^\]]+)\]`)
)

func (a *Analyzer) Supports(o model.Observation) bool {
	if o.Kind != "event.recorded" {
		return false
	}
	msg, _ := o.Payload["message"].(string)
	switch o.Payload["reason"] {
	case "FailedAttachVolume", "FailedMapVolume":
		return true
	case "FailedMount": // a missing Secret or ConfigMap has its own analyzer
		return !missingRE.MatchString(msg)
	}
	return false
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	waiting := analyze.NotStarted(in.Observations)
	named := map[string]bool{} // pods with a missing Secret or ConfigMap
	groups := map[string][]model.Observation{}
	var order []string
	for _, o := range in.Observations {
		key := o.Resource.String()
		if msg, _ := o.Payload["message"].(string); o.Kind == "event.recorded" && o.Payload["reason"] == "FailedMount" && missingRE.MatchString(msg) {
			named[key] = true
		}
		if !a.Supports(o) || !waiting[key] {
			continue
		}
		if groups[key] == nil {
			order = append(order, key)
		}
		groups[key] = append(groups[key], o)
	}
	for _, key := range order {
		if named[key] {
			continue // "timed out waiting for volumes" follows from it
		}
		// An attach error says more than the mount timeout that follows it.
		best, repeats := groups[key][0], int64(0)
		for _, o := range groups[key] {
			if n, ok := analyze.PayloadInt64(o.Payload, "count"); ok {
				repeats += n
			}
			if o.Payload["reason"] == "FailedAttachVolume" && best.Payload["reason"] != "FailedAttachVolume" {
				best = o
			}
		}
		msg, _ := best.Payload["message"].(string)
		reason, _ := best.Payload["reason"].(string)
		res := best.Resource
		claim := "The node cannot mount a volume of the pod"
		if g := multiRE.FindStringSubmatch(msg); g != nil {
			claim = fmt.Sprintf("Volume %s is still attached to another node", g[1])
		} else if g := waitRE.FindStringSubmatch(msg); g != nil {
			claim = fmt.Sprintf("The node cannot mount the volume %s of the pod", g[1])
		} else if reason == "FailedAttachVolume" {
			claim = "A volume of the pod cannot be attached to its node"
		}
		c := analyze.NewCase("volumeattach", res.Name)
		c.For("event", reason+": "+analyze.Short(strings.TrimSpace(msg), 200), score.WeightDecisive)
		c.For("waiting", "the pod is Pending and has a node", score.WeightCorroborating)
		if repeats > 2 {
			c.For("repeats", fmt.Sprintf("still failing after %d attempts", repeats), score.WeightContextual)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatVolumeAttach))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "volumeattach." + res.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Volume not attached", Description: claim, Timestamp: best.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

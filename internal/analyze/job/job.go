// Package job explains failed Jobs. Their pods often run once and are not
// restarted, so there is no crash loop to see.
package job

import (
	"context"
	"fmt"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "job" }
func (a *Analyzer) Name() string        { return "Failed Job" }
func (a *Analyzer) StatusLabel() string { return "JOBFAILED" }

// Precedence: what broke the pod (memory, image, volume) is more specific.
func (a *Analyzer) Precedence() int { return 3 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool {
	failed, _ := analyze.PayloadInt64(o.Payload, "failed")
	succeeded, _ := analyze.PayloadInt64(o.Payload, "succeeded")
	if o.Payload["none_wanted"] == true {
		return false // it is suspended, and the rule about that says so
	}
	// A Job that can still finish its work is not broken yet.
	return o.Kind == "job.state" && (o.Payload["failed_condition"] == true || o.Payload["in_vain"] == true || failed > 0 && succeeded == 0 && o.Payload["trying"] != true)
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	oom := analyze.OOMKilled(in.Observations)
	faults := analyze.SpecFaults(in.Observations)
	seen := map[string]bool{}
	for _, o := range in.Observations {
		if !a.Supports(o) || seen[o.Resource.String()] {
			continue
		}
		seen[o.Resource.String()] = true
		name := o.Resource.Name
		pods := map[string]bool{}
		killed := false
		for _, p := range in.Observations {
			if p.Kind == "pod.state" && p.Resource.Namespace == o.Resource.Namespace && p.Payload["owner_kind"] == "Job" && p.Payload["owner_name"] == name {
				pods[p.Resource.String()] = true
				killed = killed || oom[p.Resource.String()]
			}
		}
		var fault *analyze.SpecFault
		code, exited, line := int64(0), false, ""
		var last time.Time
		for _, p := range in.Observations {
			if !pods[p.Resource.String()] {
				continue
			}
			if f, ok := faults[p.Resource.String()]; ok && fault == nil {
				fault = &f
			}
			switch p.Kind {
			case "container.terminated":
				// The latest one counts, wherever it is in the list.
				if n, ok := analyze.PayloadInt64(p.Payload, "exit_code"); ok && n != 0 && !p.Timestamp.Before(last) {
					code, exited, last = n, true, p.Timestamp
				}
			case "log.snippet":
				if l, ok := analyze.ErrorLine(p); ok {
					line = l
				} else if line == "" {
					line = analyze.LastLine(p)
				}
			}
		}
		reason, _ := o.Payload["reason"].(string)
		failed, _ := analyze.PayloadInt64(o.Payload, "failed")
		c := analyze.NewCase("job", name)
		what := "its container exits with an error"
		if exited {
			what = fmt.Sprintf("its container exits with code %d", code)
		}
		claim := fmt.Sprintf("Job %s is failing: %s", name, what)
		if o.Payload["failed_condition"] == true {
			claim = fmt.Sprintf("Job %s failed: %s", name, what)
			if reason == "DeadlineExceeded" {
				claim = fmt.Sprintf("Job %s failed: it ran longer than activeDeadlineSeconds allows", name)
			}
			c.For("failed", "Job condition: Failed ("+reason+")", score.WeightDecisive)
		} else {
			c.For("retrying", "the Job is still retrying", score.WeightPrimary)
			if o.Payload["in_vain"] == true {
				claim += fmt.Sprintf(". %d of its pods failed, and it still tries again", failed)
			}
		}
		if failed > 0 {
			c.For("pods", fmt.Sprintf("%d failed pod(s)", failed), score.WeightContextual)
		}
		if exited {
			c.For("exit", fmt.Sprintf("exit code %d", code), score.WeightSupporting)
		}
		if line != "" {
			c.For("log", fmt.Sprintf("log: %q", line), score.WeightContextual)
			c.HasLog()
		}
		if fault != nil && !killed {
			c.For(fault.Key, fault.Label(), score.WeightSupporting)
			claim += ". " + fault.Claim
		}
		if killed {
			c.Against("oom", "OOMKilled present (more specific explanation)", score.WeightDecisive)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatJob))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "job." + name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Job failed", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

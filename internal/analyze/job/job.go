// Package job explains failed Jobs. Their pods often run once and are not
// restarted, so there is no crash loop to see.
package job

import (
	"context"
	"fmt"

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
	return o.Kind == "job.state" && (o.Payload["failed_condition"] == true || failed > 0 && succeeded == 0)
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	oom := analyze.OOMKilled(in.Observations)
	seen := map[string]bool{}
	for _, o := range in.Observations {
		if o.Payload["suspended"] == true && (o.Kind == "job.state" || o.Kind == "cronjob.state") && !seen[o.Resource.String()] {
			seen[o.Resource.String()] = true
			claim := fmt.Sprintf("%s is suspended, so it starts no pods until somebody resumes it", o.Resource)
			c := analyze.NewCase("job", o.Resource.Name)
			c.For("suspended", "suspend is true", score.WeightDecisive)
			hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatSuspended))
			evidence = append(evidence, c.Evidence()...)
			findings = append(findings, model.Finding{ID: "job." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevWarning, Title: "Suspended", Description: claim, Timestamp: o.Timestamp})
			continue
		}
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
		code, exited, line := int64(0), false, ""
		for _, p := range in.Observations {
			if !pods[p.Resource.String()] {
				continue
			}
			switch p.Kind {
			case "container.terminated":
				if n, ok := analyze.PayloadInt64(p.Payload, "exit_code"); ok && n != 0 {
					code, exited = n, true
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
		}
		if failed > 0 {
			c.For("pods", fmt.Sprintf("%d failed pod(s)", failed), score.WeightContextual)
		}
		if exited {
			c.For("exit", fmt.Sprintf("exit code %d", code), score.WeightSupporting)
		}
		if line != "" {
			c.For("log", fmt.Sprintf("log: %q", line), score.WeightContextual)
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

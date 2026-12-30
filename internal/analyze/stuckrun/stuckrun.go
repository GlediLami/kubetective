// Package stuckrun finds Jobs that run and do not end. Their pods look healthy, and
// what is missing are the runs after them.
package stuckrun

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "stuckrun" }
func (a *Analyzer) Name() string        { return "Job That Does Not End" }
func (a *Analyzer) StatusLabel() string { return "JOBSTUCK" }

// Precedence: a pod that is broken says more.
func (a *Analyzer) Precedence() int { return 1 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool {
	return o.Kind == "cronjob.state" && o.Payload["concurrency_policy"] != nil
}

// minSkipped is how many runs have to be missing. One can be a run that took a bit
// longer than the schedule.
const minSkipped = 2

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	add := func(c *analyze.Case, o model.Observation, claim, noLog string) {
		h := c.Hypothesis(claim, model.CatJob)
		h.ClaimNoLog = noLog
		hypotheses = append(hypotheses, h)
		evidence = append(evidence, c.Evidence()...)
		text := claim
		if noLog != "" {
			text = noLog
		}
		findings = append(findings, model.Finding{ID: h.ID, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Job does not end", Description: text, Timestamp: o.Timestamp})
	}
	held := map[string]bool{}
	beside := sidecars(in.Observations)
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		job, _ := o.Payload["active_job"].(string)
		num := func(k string) int64 { n, _ := analyze.PayloadInt64(o.Payload, k); return n }
		switch o.Payload["concurrency_policy"] {
		case "Forbid":
			// A run that is not yet longer than an earlier one can still be in time.
			if num("skipped") < minSkipped || num("active_seconds") < analyze.RunStuckAfter || num("active_seconds") <= num("usual_seconds") {
				continue
			}
			held[job] = true
			c := analyze.NewCase("stuckrun", o.Resource.Name)
			since, _ := o.Payload["active_since"].(string)
			age := analyze.Age(time.Duration(num("active_seconds")) * time.Second)
			c.For("active", fmt.Sprintf("job/%s is active since %s (%s)", job, since, age), score.WeightPrimary)
			c.For("skipped", fmt.Sprintf("%d runs were skipped since then, because concurrencyPolicy is Forbid", num("skipped")), score.WeightStrong)
			if u := num("usual_seconds"); u > 0 {
				c.For("usual", fmt.Sprintf("the longest finished run took %s", analyze.Age(time.Duration(u)*time.Second)), score.WeightSupporting)
			}
			claim := fmt.Sprintf("%s starts no new run: job/%s still runs since %s (%s), and concurrencyPolicy is Forbid. %d runs were skipped since then", o.Resource, job, since, age, num("skipped"))
			for _, b := range beside {
				if b.job.Name == job {
					b.evidence(c)
					claim += ". Of that run, " + b.text()
				}
			}
			noLog := ""
			if line := lastLine(in.Observations, o.Resource.Namespace, job); line != "" {
				c.For("log", fmt.Sprintf("last log line: %q", line), score.WeightContextual)
				c.HasLog()
				claim, noLog = claim+fmt.Sprintf(". The last line of its log: %q", line), claim
			}
			add(c, o, claim, noLog)
		case "Replace":
			if num("replaced_seconds") < analyze.RunStuckAfter {
				continue // too early to say
			}
			c := analyze.NewCase("stuckrun", o.Resource.Name)
			c.For("replaced", fmt.Sprintf("%d runs were stopped for the next one, and none finished", num("replaced")), score.WeightDecisive)
			c.For("policy", "concurrencyPolicy is Replace", score.WeightSupporting)
			add(c, o, fmt.Sprintf("No run of %s ends: each one still runs when the next one is due, and concurrencyPolicy Replace stops it then. That happened to %d runs", o.Resource, num("replaced")), "")
		}
	}
	for _, s := range beside {
		if held[s.job.Name] {
			continue // said there
		}
		c := analyze.NewCase("stuckrun", s.job.Name)
		s.evidence(c)
		add(c, s.pod, fmt.Sprintf("%s does not end: %s", s.job, s.text()), "")
	}
	return findings, hypotheses, evidence, nil
}

// sidecarRE matches containers that only accompany another one. With any other name, two
// containers of a Job can both be work, and one is done before the other.
var sidecarRE = regexp.MustCompile(`(?i)proxy|sidecar|envoy|agent|fluent|exporter|mesh|filebeat|promtail|collector`)

type sidecar struct {
	pod        model.Observation
	job        model.ResourceRef
	done, left string
	ago        time.Duration
}

func (s sidecar) text() string {
	return fmt.Sprintf("the container %s has finished, and the sidecar %s still runs", s.done, s.left)
}

func (s sidecar) evidence(c *analyze.Case) {
	c.For("ended", fmt.Sprintf("container %s ended with success %s ago", s.done, analyze.Age(s.ago)), score.WeightPrimary)
	c.For("sidecar", fmt.Sprintf("container %s still runs", s.left), score.WeightStrong)
}

func sidecars(obs []model.Observation) []sidecar {
	var out []sidecar
	for _, p := range obs {
		owner, _ := p.Payload["owner_name"].(string)
		if p.Kind != "pod.state" || p.Payload["owner_kind"] != "Job" || p.Payload["phase"] != "Running" {
			continue
		}
		s := sidecar{pod: p, job: model.ResourceRef{Kind: "job", Namespace: p.Resource.Namespace, Name: owner}}
		others := 0
		for _, o := range obs {
			name, _ := o.Payload["container"].(string)
			if o.Resource != p.Resource || o.Payload["init"] == true {
				continue
			}
			switch o.Kind {
			case "container.terminated":
				if o.Payload["reason"] != "Completed" {
					others++
					continue
				}
				s.done = name
				if n, ok := analyze.PayloadInt64(o.Payload, "finished_seconds"); ok {
					s.ago = time.Duration(n) * time.Second
				}
			case "container.running":
				_, added := analyze.Injected(obs, p.Resource, name)
				if added || sidecarRE.MatchString(name) {
					s.left = name
				} else {
					others++
				}
			case "container.waiting":
				others++
			}
		}
		if s.done != "" && s.left != "" && others == 0 && s.ago >= analyze.RunStuckAfter*time.Second {
			out = append(out, s)
		}
	}
	return out
}

func lastLine(obs []model.Observation, ns, job string) string {
	pods := map[string]bool{}
	for _, o := range obs {
		if o.Kind == "pod.state" && o.Resource.Namespace == ns && o.Payload["owner_kind"] == "Job" && o.Payload["owner_name"] == job {
			pods[o.Resource.String()] = true
		}
	}
	for _, o := range obs {
		if o.Kind == "log.snippet" && pods[o.Resource.String()] {
			return analyze.LastLine(o)
		}
	}
	return ""
}

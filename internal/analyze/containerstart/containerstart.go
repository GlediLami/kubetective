// Package containerstart finds containers whose process the runtime cannot
// start: a command that does not exist, no permission to run it, or a bad
// mount. The application code never ran, so there is no log to read.
package containerstart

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

func (a *Analyzer) ID() string          { return "containerstart" }
func (a *Analyzer) Name() string        { return "Container Start Failure" }
func (a *Analyzer) StatusLabel() string { return "STARTERROR" }

// Precedence: more specific than the crash loop it leads to.
func (a *Analyzer) Precedence() int { return 5 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

var (
	notFoundRE = regexp.MustCompile(`exec: "([^"]+)": (?:executable file not found|stat .*no such file)|stat (\S+): no such file or directory`)
	deniedRE   = regexp.MustCompile(`exec: "([^"]+)": permission denied`)
	formatRE   = regexp.MustCompile(`exec format error`)
	mountRE    = regexp.MustCompile(`error mounting|not a directory: unknown|Are you trying to mount a directory onto a file`)
	rootRE     = regexp.MustCompile(`runAsNonRoot and image`)
)

func why(msg string) string {
	if g := deniedRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("no permission to run %q", g[1])
	}
	if mountRE.MatchString(msg) {
		return "a volume cannot be mounted at the given path"
	}
	if g := notFoundRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("the command %q does not exist in the image", g[1]+g[2])
	}
	if formatRE.MatchString(msg) {
		return "the image was built for another CPU architecture"
	}
	if rootRE.MatchString(msg) {
		return "the image runs as root and runAsNonRoot forbids it"
	}
	return "the container runtime reports an error"
}

func (a *Analyzer) Supports(o model.Observation) bool {
	msg, _ := o.Payload["message"].(string)
	switch o.Payload["reason"] {
	case "CreateContainerError", "RunContainerError", "PreCreateHookError", "PostStartHookError":
		return o.Kind == "container.waiting"
	case "CreateContainerConfigError": // others are a missing Secret or ConfigMap
		return o.Kind == "container.waiting" && rootRE.MatchString(msg)
	case "StartError", "ContainerCannotRun":
		return o.Kind == "container.terminated"
	}
	return false
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	best := map[string]model.Observation{}
	var order []string
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		key := o.Resource.String()
		cur, ok := best[key]
		if !ok {
			order = append(order, key)
		}
		if msg, _ := cur.Payload["message"].(string); !ok || msg == "" {
			best[key] = o
		}
	}
	restarts := map[string]int64{}
	for _, o := range in.Observations {
		if n, ok := analyze.PayloadInt64(o.Payload, "restarts"); ok && strings.HasPrefix(o.Kind, "container.") {
			restarts[o.Resource.String()] = max(n, restarts[o.Resource.String()])
		}
	}
	for _, key := range order {
		o := best[key]
		msg, _ := o.Payload["message"].(string)
		reason, _ := o.Payload["reason"].(string)
		name, _ := o.Payload["container"].(string)
		claim := fmt.Sprintf("Container %s cannot start: %s", name, why(msg))
		c := analyze.NewCase("containerstart", o.Resource.Name)
		c.For("state", "container state: "+reason, score.WeightDecisive)
		if msg != "" {
			c.For("message", "runtime: "+analyze.Short(strings.TrimSpace(msg), 200), score.WeightStrong)
		}
		if n := restarts[key]; n > 1 {
			c.For("restarts", fmt.Sprintf("the same after %d restarts", n), score.WeightContextual)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatContainerStart))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "containerstart." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "Container cannot start", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

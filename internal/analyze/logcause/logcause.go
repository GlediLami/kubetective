// Package logcause reads the few log lines that name their own cause, whatever
// the application is: a denied API call, a binary for another CPU, a GPU that is
// full or not there.
package logcause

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

func (a *Analyzer) ID() string   { return "logcause" }
func (a *Analyzer) Name() string { return "Cause Named in the Log" }

// StatusLabel: the state of the pod is still the crash loop.
func (a *Analyzer) StatusLabel() string { return "" }
func (a *Analyzer) Precedence() int     { return 0 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return o.Kind == "log.snippet" }

type sign struct {
	re    *regexp.Regexp
	cat   model.HypothesisCategory
	claim func(m []string, asksGPU bool) string
}

func fixed(s string) func([]string, bool) string { return func([]string, bool) string { return s } }

// escapedRE matches the quotes of a message inside a JSON log.
var escapedRE = regexp.MustCompile(`\\+"`)

var signs = []sign{
	{regexp.MustCompile(`(?i)User "([^"]+)" cannot (\w+) resource "([^"]+)"(?: in API group "([^"]*)")?(?: in the namespace "([^"]+)"| at the (cluster) scope)?`), model.CatPermission, denied},
	{regexp.MustCompile(`(?i)exec format error`), model.CatContainerStart, fixed("The program was built for another CPU architecture than the one of the node (exec format error)")},
	{regexp.MustCompile(`(?i)(?:CUDA|HIP|GPU|VRAM)[ :.a-z]{0,30}out of memory|CUDA_ERROR_OUT_OF_MEMORY|CUDA error: out of memory|no available memory for the cache blocks|RESOURCE_EXHAUSTED: (?:OOM|Out of memory)|OOM when allocating tensor.*GPU`), model.CatGPU,
		fixed("The memory of the GPU is full. This is not the memory limit of the container")},
	{regexp.MustCompile(`(?i)no CUDA GPUs are available|found no NVIDIA driver|no CUDA-capable device|libcuda\.so[.\d]*: cannot open|couldn't communicate with the NVIDIA driver|torch not compiled with CUDA`), model.CatGPU, noGPU},
	{regexp.MustCompile(`(?i)CUDA driver version is insufficient|NVIDIA driver on your system is too old|driver/library version mismatch`), model.CatGPU,
		fixed("The GPU driver of the node does not fit the CUDA version of the image")},
}

func denied(m []string, _ bool) string {
	who := m[1]
	if p := strings.Split(who, ":"); len(p) == 4 && p[1] == "serviceaccount" {
		who = "ServiceAccount " + p[2] + "/" + p[3]
	}
	what := m[3]
	if m[4] != "" {
		what += "." + m[4]
	}
	where := ""
	if m[5] != "" {
		where = " in namespace " + m[5]
	} else if m[6] != "" {
		where = " in the whole cluster"
	}
	return fmt.Sprintf("Missing permission: %s may not %s %s%s (RBAC)", who, m[2], what, where)
}

var (
	accountRE = regexp.MustCompile(`^system:serviceaccount:[a-z0-9-]+:[a-z0-9.-]+$`)
	verbRE    = regexp.MustCompile(`^(get|list|watch|create|update|patch|delete|deletecollection|use|bind|escalate|impersonate)$`)
	nameRE    = regexp.MustCompile(`^[a-z0-9./-]*$`)
)

// plainNames reports a denied call that consists of Kubernetes names only. The
// log can hold any text in these places, for example the email of a person.
func plainNames(m []string) bool {
	return accountRE.MatchString(m[1]) && verbRE.MatchString(m[2]) && nameRE.MatchString(m[3]) && nameRE.MatchString(m[4]) && nameRE.MatchString(m[5])
}

func noGPU(_ []string, asks bool) string {
	if !asks {
		return "The application finds no GPU, and the pod does not ask for one (no GPU in its resource limits)"
	}
	return "The application finds no GPU, although the pod asks for one. The driver or the container runtime of the node does not pass it on"
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	broken := analyze.Failing(in.Observations)
	oom, kills := analyze.OOMKilled(in.Observations), analyze.ProbeKills(in.Observations)
	exits := map[string]int64{}
	gpu := map[string]bool{}
	for _, o := range in.Observations {
		key := o.Resource.String()
		switch o.Kind {
		case "container.terminated":
			if n, _ := analyze.PayloadInt64(o.Payload, "exit_code"); n != 0 {
				exits[key] = n
			}
		case "container.spec":
			for _, k := range []string{"limits", "requests"} {
				l, _ := analyze.PayloadStringMap(o.Payload, k)
				for name := range l {
					gpu[key] = gpu[key] || strings.Contains(name, "gpu")
				}
			}
		}
	}
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	done := map[string]bool{}
	for _, o := range in.Observations {
		key := o.Resource.String()
		// The same line in the log of a pod that works is not an incident.
		if !a.Supports(o) || done[key] || !broken[key] {
			continue
		}
		s, m, line, later := match(analyze.PayloadStrings(o.Payload, "lines"))
		if s == nil {
			continue
		}
		done[key] = true
		claim := s.claim(m, gpu[key])
		c := analyze.NewCase("logcause", o.Resource.Name)
		c.For("line", fmt.Sprintf("log: %q", analyze.CleanLine(line)), score.WeightDecisive)
		c.HasLog()
		if n := exits[key]; n != 0 && kills[key] == 0 && !oom[key] {
			c.For("exit", fmt.Sprintf("the container ends with exit code %d", n), score.WeightPrimary)
		} else {
			c.For("broken", "the pod is not ready", score.WeightCorroborating)
		}
		if later != "" {
			c.Against("later", fmt.Sprintf("the log goes on, with another error: %q", analyze.CleanLine(later)), score.WeightStrong)
			c.HasLog()
		}
		if oom[key] {
			c.Against("oom", "OOMKilled present (more specific explanation)", score.WeightDecisive)
		}
		h := c.Hypothesis(claim, s.cat)
		if s.cat == model.CatPermission && !plainNames(m) {
			h.ClaimNoLog = "Missing permission: the API server denied a request of the application (RBAC)"
		}
		hypotheses = append(hypotheses, h)
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "logcause." + o.Resource.Name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "The log names the cause", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

var (
	errorRE = regexp.MustCompile(`(?i)\b(error|fatal|panic|exception|failed|critical)\b|Error:|Exception:`)
	// farewellRE are the lines that programs write after any error.
	farewellRE = regexp.MustCompile(`(?i)startup failed|exiting|exited|shut(ting)? ?down|exit (code|status)|terminated|traceback`)
)

// Later returns the last error in the lines, or "". A program that went on to
// another error did not end because of the line before.
func Later(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		if l := escapedRE.ReplaceAllString(lines[i], `"`); errorRE.MatchString(l) && !farewellRE.MatchString(l) {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// match returns the last line that names a cause, and an error of another kind
// that came after it.
func match(lines []string) (s *sign, m []string, line, later string) {
	for i := len(lines) - 1; i >= 0; i-- {
		l := escapedRE.ReplaceAllString(lines[i], `"`)
		for j := range signs {
			if m := signs[j].re.FindStringSubmatch(l); m != nil {
				return &signs[j], m, strings.TrimSpace(l), Later(lines[i+1:])
			}
		}
	}
	return nil, nil, "", ""
}

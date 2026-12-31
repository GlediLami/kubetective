// Package custom turns rules written in YAML into analyzers. A rule names the
// facts it needs. When all of them are there, it adds its cause to the ranking,
// with a score like every built-in one.
package custom

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	maxFileSize = 1 << 20
	maxRules    = 200
	maxText     = 500
)

// Rule is one rule of the user. It is an analyzer.
type Rule struct {
	RuleID   string      `yaml:"id"`
	Title    string      `yaml:"title"`
	Cause    string      `yaml:"cause"`
	Action   string      `yaml:"action"`
	Who      string      `yaml:"who"` // a model.Side, or ""
	Severity string      `yaml:"severity"`
	When     []Condition `yaml:"when"`
	Unless   []Condition `yaml:"unless"`
}

// Condition matches one observation.
type Condition struct {
	Kind     string   `yaml:"kind"`
	Field    string   `yaml:"field"`
	Equals   *string  `yaml:"equals"`
	Contains string   `yaml:"contains"`
	Matches  string   `yaml:"matches"`
	Above    *float64 `yaml:"above"`
	Below    *float64 `yaml:"below"`
	Weight   string   `yaml:"weight"`
	Label    string   `yaml:"label"`
	// Anywhere also looks at other resources in the investigation, such as the
	// node of a pod.
	Anywhere bool `yaml:"anywhere"`

	re *regexp.Regexp
}

type ruleFile struct {
	Rules []*Rule `yaml:"rules"`
}

var weights = map[string]float64{
	"": score.WeightDecisive, "decisive": score.WeightDecisive, "primary": score.WeightPrimary, "strong": score.WeightStrong,
	"corroborating": score.WeightCorroborating, "supporting": score.WeightSupporting, "contextual": score.WeightContextual,
}

var severities = map[string]model.Severity{
	"": model.SevHigh, "critical": model.SevCritical, "high": model.SevHigh, "warning": model.SevWarning, "info": model.SevInfo,
}

// Kinds are the facts a rule can ask for.
var Kinds = []string{
	"certificate.state", "container.running", "container.spec", "container.terminated", "container.waiting", "dependency.dependent", "dependency.state",
	"deployment.state", "event.recorded", "gateway.state", "git.commit", "gitops.state", "gitops.update", "hpa.state", "job.state", "loadbalancer.state", "log.snippet",
	"metric.series", "network.dns", "network.hostdns", "node.capacity", "node.condition", "pod.state", "pvc.state", "resource.owner", "resource.terminating",
	"rollout.changed", "route.state", "service.state", "webhook.state", "workload.state",
}

var idRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,48}[a-z0-9])?$`)

// Load reads the rules from a file, or from every .yaml and .yml file of a
// directory. One mistake refuses them all.
func Load(path string) ([]*Rule, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("rules: %w", err)
	}
	files := []string{path}
	if info.IsDir() {
		files = nil
		for _, ext := range []string{"*.yaml", "*.yml"} {
			m, _ := filepath.Glob(filepath.Join(path, ext))
			files = append(files, m...)
		}
		sort.Strings(files)
		if len(files) == 0 {
			return nil, fmt.Errorf("rules: no .yaml file in %s", path)
		}
	}
	var out []*Rule
	from := map[string]string{}
	for _, f := range files {
		rules, err := loadFile(f)
		if err != nil {
			return nil, fmt.Errorf("rules: %s: %w", f, err)
		}
		for _, r := range rules {
			if other, dup := from[r.RuleID]; dup {
				return nil, fmt.Errorf("rules: %s: rule %q is already in %s", f, r.RuleID, other)
			}
			from[r.RuleID] = f
		}
		out = append(out, rules...)
	}
	if len(out) > maxRules {
		return nil, fmt.Errorf("rules: %d rules, the limit is %d", len(out), maxRules)
	}
	return out, nil
}

func loadFile(path string) ([]*Rule, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFileSize {
		return nil, errors.New("the file is larger than 1 MiB")
	}
	return Parse(b)
}

// Parse reads and checks rules. A field it does not know is an error, because a
// typo would otherwise switch off a condition.
func Parse(b []byte) ([]*Rule, error) {
	var file ruleFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(file.Rules) == 0 {
		return nil, errors.New("no rules found, the file needs a list called \"rules\"")
	}
	for i, r := range file.Rules {
		if r == nil {
			return nil, fmt.Errorf("rule %d is empty", i+1)
		}
		if err := r.check(); err != nil {
			return nil, fmt.Errorf("rule %d (%s): %w", i+1, r.RuleID, err)
		}
	}
	return file.Rules, nil
}

func (r *Rule) check() error {
	switch {
	case !idRE.MatchString(r.RuleID):
		return errors.New("id must be lower-case letters, digits and dashes, at most 50")
	case r.Cause == "":
		return errors.New("cause is missing")
	case len(r.Cause) > maxText || len(r.Action) > maxText || len(r.Title) > maxText:
		return fmt.Errorf("a text is longer than %d characters", maxText)
	case len(r.When) == 0:
		return errors.New("it needs at least one condition under \"when\"")
	}
	if _, ok := severities[r.Severity]; !ok {
		return fmt.Errorf("unknown severity %q (critical, high, warning, info)", r.Severity)
	}
	if r.Who != "" && !slices.Contains(model.Sides, model.Side(r.Who)) {
		return fmt.Errorf("unknown who %q (workload, cluster-setup, platform, unclear)", r.Who)
	}
	if r.Title == "" {
		r.Title = r.RuleID
	}
	if r.When[0].Anywhere {
		return errors.New("the first condition decides which resource the cause is about, so it cannot be \"anywhere\"")
	}
	for name, list := range map[string][]Condition{"when": r.When, "unless": r.Unless} {
		for i := range list {
			if err := list[i].check(); err != nil {
				return fmt.Errorf("%s, condition %d: %w", name, i+1, err)
			}
		}
	}
	return nil
}

func (c *Condition) check() error {
	i := sort.SearchStrings(Kinds, c.Kind)
	if i == len(Kinds) || Kinds[i] != c.Kind {
		return fmt.Errorf("unknown kind %q, see `kubetective rules kinds`", c.Kind)
	}
	if _, ok := weights[c.Weight]; !ok {
		return fmt.Errorf("unknown weight %q (decisive, primary, strong, corroborating, supporting, contextual)", c.Weight)
	}
	tests := 0
	for _, set := range []bool{c.Equals != nil, c.Contains != "", c.Matches != "", c.Above != nil, c.Below != nil} {
		if set {
			tests++
		}
	}
	if tests > 1 {
		return errors.New("use one of equals, contains, matches, above and below, and a second condition for more")
	}
	if tests == 1 && c.Field == "" {
		return errors.New("field is missing")
	}
	if len(c.Label) > maxText {
		return fmt.Errorf("the label is longer than %d characters", maxText)
	}
	if c.Matches != "" {
		re, err := regexp.Compile(c.Matches)
		if err != nil {
			return err
		}
		c.re = re
	}
	return nil
}

// match returns the value that fits. Without a test the field only has to be
// there, and without a field the observation does.
func (c *Condition) match(o model.Observation) (string, bool) {
	if o.Kind != c.Kind {
		return "", false
	}
	if c.Field == "" {
		return "", true
	}
	for _, v := range values(o.Payload, strings.Split(c.Field, ".")) {
		if c.test(v) {
			return v, true
		}
	}
	return "", false
}

func (c *Condition) test(v string) bool {
	switch {
	case c.Equals != nil:
		return v == *c.Equals
	case c.Contains != "":
		return strings.Contains(v, c.Contains)
	case c.re != nil:
		return c.re.MatchString(v)
	case c.Above != nil:
		f, err := strconv.ParseFloat(v, 64)
		return err == nil && f > *c.Above
	case c.Below != nil:
		f, err := strconv.ParseFloat(v, 64)
		return err == nil && f < *c.Below
	}
	return true
}

// values collects what a path leads to. A list is searched element by element.
func values(v any, path []string) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case map[string]any:
		if len(path) == 0 {
			return nil
		}
		return values(t[path[0]], path[1:])
	case map[string]string:
		if len(path) == 0 {
			return nil
		}
		if s, ok := t[strings.Join(path, ".")]; ok {
			return []string{s}
		}
		return nil
	case []any:
		var out []string
		for _, x := range t {
			out = append(out, values(x, path)...)
		}
		return out
	case []map[string]any:
		var out []string
		for _, x := range t {
			out = append(out, values(x, path)...)
		}
		return out
	case []string:
		if len(path) > 0 {
			return nil
		}
		return t
	}
	if len(path) > 0 {
		return nil
	}
	return []string{fmt.Sprint(v)}
}

// The analyzer.

func (r *Rule) ID() string          { return "rule-" + r.RuleID }
func (r *Rule) Name() string        { return r.Title }
func (r *Rule) StatusLabel() string { return "CUSTOMRULE" }

// Precedence: a rule somebody wrote for this cluster knows more than a general
// one.
func (r *Rule) Precedence() int { return 9 }

func (r *Rule) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (r *Rule) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (r *Rule) Supports(o model.Observation) bool {
	_, ok := r.When[0].match(o)
	return ok
}

func (r *Rule) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	done := map[string]bool{}
	for _, o := range in.Observations {
		key := o.Resource.String()
		if done[key] || !r.Supports(o) {
			continue
		}
		done[key] = true
		c, ok := r.evaluate(in.Observations, o.Resource)
		if !ok {
			continue
		}
		cause := strings.NewReplacer("{kind}", o.Resource.Kind, "{name}", o.Resource.Name, "{namespace}", o.Resource.Namespace).Replace(r.Cause)
		h := c.Hypothesis(cause, model.CatCustom)
		h.Action, h.Side = r.Action, model.Side(r.Who)
		hypotheses = append(hypotheses, h)
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: r.ID() + "." + o.Resource.Name, Analyzer: r.ID(), Severity: severities[r.Severity], Title: r.Title, Description: cause, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

func (r *Rule) evaluate(obs []model.Observation, res model.ResourceRef) (*analyze.Case, bool) {
	find := func(c *Condition) (model.Observation, string, bool) {
		for _, o := range obs {
			if !c.Anywhere && o.Resource != res {
				continue
			}
			if v, ok := c.match(o); ok {
				return o, v, true
			}
		}
		return model.Observation{}, "", false
	}
	for i := range r.Unless {
		if _, _, ok := find(&r.Unless[i]); ok {
			return nil, false
		}
	}
	c := analyze.NewCase(r.ID(), res.Name)
	var first string
	for i := range r.When {
		w := &r.When[i]
		o, v, ok := find(w)
		if !ok {
			return nil, false
		}
		if first == "" {
			first = o.ID
		}
		label := w.Label
		if label == "" {
			if label = w.Kind; w.Field != "" {
				label += " " + w.Field + ": " + analyze.Short(redact.Scrub(v), 160)
			}
		}
		key := strconv.Itoa(i + 1)
		if w.Kind == "log.snippet" {
			key += ".log"
		}
		c.From(o.ID).For(key, label, weights[w.Weight])
		// A container can end with the last lines of its log as its message
		// (terminationMessagePolicy).
		if w.Kind == "log.snippet" || w.Kind == "container.terminated" && w.Field == "message" {
			c.HasLog()
		}
	}
	// The match itself counts, because the rule was written for this case. One
	// decisive condition is then enough to rank before a plain crash loop.
	c.From(first).For("rule", "your rule "+r.RuleID+" matches", score.WeightPrimary)
	return c, true
}

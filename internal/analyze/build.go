package analyze

import (
	"github.com/GlediLami/kubetective/internal/hypothesis"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

// Case collects the evidence for one hypothesis, so an analyzer states each
// fact once and gets matching evidence records and score lines.
type Case struct {
	prefix   string
	resource string
	terms    []score.EvidenceTerm
	evidence []model.Evidence
	missing  []string
	facts    []string
}

// NewCase starts a case for the hypothesis "<prefix>.<resource>".
func NewCase(prefix, resource string) *Case {
	return &Case{prefix: prefix, resource: resource}
}

// From names the observations that the evidence added next was read from. Use it
// when no rule in trace.go can find them.
func (c *Case) From(ids ...string) *Case {
	c.facts = ids
	return c
}

// For adds supporting evidence.
func (c *Case) For(key, label string, weight float64) { c.add(key, label, weight, +1) }

// Against adds contradicting evidence.
func (c *Case) Against(key, label string, weight float64) {
	c.add(key, "contradicting: "+label, weight, -1)
}

// HasLog marks the evidence added last: its label has log text in it. Such a label
// stays on this machine, see model.ScoreLine.
func (c *Case) HasLog() { c.terms[len(c.terms)-1].Log = true }

// Missing records evidence that was expected and not collected. Each one costs
// the hypothesis the standard gap penalty.
func (c *Case) Missing(key string) {
	c.missing = append(c.missing, hypothesis.NewID(c.prefix, c.resource)+"."+key)
}

func (c *Case) add(key, label string, weight float64, polarity int) {
	id := hypothesis.NewID(c.prefix, c.resource) + "." + key
	e := model.Evidence{ID: id, Claim: label, Weight: weight, Strength: 1.0, Facts: c.facts}
	if len(c.facts) > 0 {
		e.Observation = c.facts[0]
	}
	c.evidence = append(c.evidence, e)
	c.terms = append(c.terms, score.EvidenceTerm{ID: id, Label: label, Weight: weight, Strength: 1.0, Polarity: polarity})
}

// Evidence returns the collected evidence records.
func (c *Case) Evidence() []model.Evidence { return c.evidence }

// Hypothesis scores the case.
func (c *Case) Hypothesis(claim string, cat model.HypothesisCategory) model.Hypothesis {
	bd := score.Breakdown(model.Hypothesis{}, c.terms, len(c.missing))
	h := model.Hypothesis{
		ID:       hypothesis.NewID(c.prefix, c.resource),
		Claim:    claim,
		Category: cat,
		Status:   model.StatusLikely,
		Score:    &bd,
		Missing:  c.missing,
	}
	for _, e := range c.evidence {
		h.Evidence = append(h.Evidence, e.ID)
	}
	return h
}

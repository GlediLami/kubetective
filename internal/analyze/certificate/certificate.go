// Package certificate finds TLS certificates that expired, that are not renewed in
// time, or that were never issued.
// It reads the status that cert-manager writes, never the Secret.
package certificate

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "certificate" }
func (a *Analyzer) Name() string        { return "TLS Certificate" }
func (a *Analyzer) StatusLabel() string { return "CERTIFICATE" }
func (a *Analyzer) Precedence() int     { return 2 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

// issueGrace is how long an issuer may take. A DNS challenge needs minutes.
const issueGrace = 10 * 60

// Broken reports a certificate that clients refuse, or that was never issued.
func Broken(o model.Observation) (expired, notIssued bool) {
	if o.Kind != "certificate.state" {
		return false, false
	}
	left, issued := analyze.PayloadInt64(o.Payload, "seconds_left")
	age, _ := analyze.PayloadInt64(o.Payload, "age_seconds")
	return issued && left <= 0, !issued && o.Payload["ready"] == false && (age >= issueGrace || noIssuer(o))
}

func (a *Analyzer) Supports(o model.Observation) bool {
	expired, notIssued := Broken(o)
	_, soon := Expiring(o)
	return expired || notIssued || soon && o.Payload["target"] == true
}

// Expiry is a certificate that still works and is not renewed as it should be.
type Expiry struct {
	Claim, Name string
	// Urgent is set when little of its life is left.
	Urgent bool
	Facts  []Fact
}

// Fact is one reason for an Expiry.
type Fact struct {
	Key, Label string
	Weight     float64
}

const (
	hour, day = 60 * 60, 24 * 60 * 60
	// An issuer may take minutes, and cert-manager tries again after an hour. A
	// certificate with a long life can wait longer before that is worth a word.
	minLate, maxLate = 10 * 60, day
	lateShare        = 20 // one part in 20 of its life
	defaultPercent   = 10
)

// Expiring reports a certificate whose renewal is late, or that has little life
// left and no renewal planned. The limits follow the length of its life: 7 days are
// little for a year and plenty for a day. One that waits for its renewal is fine.
func Expiring(o model.Observation) (*Expiry, bool) {
	left, issued := analyze.PayloadInt64(o.Payload, "seconds_left")
	if o.Kind != "certificate.state" || !issued || left <= 0 {
		return nil, false
	}
	life, lifeKnown := analyze.PayloadInt64(o.Payload, "life_seconds")
	percent, set := analyze.PayloadInt64(o.Payload, "warn_percent")
	if !set {
		percent = defaultPercent
	}
	little := lifeKnown && left*100 < life*percent
	renew, planned := analyze.PayloadInt64(o.Payload, "seconds_to_renewal")
	failed, _ := analyze.PayloadInt64(o.Payload, "failed_attempts")
	late := int64(maxLate)
	if lifeKnown {
		late = min(max(life/lateShare, minLate), maxLate)
	}
	switch {
	case planned && renew >= 0:
		return nil, false
	case planned && failed == 0 && !noIssuer(o) && -renew < late && !(little && -renew > minLate):
		return nil, false // cert-manager is at it
	case !planned && !little:
		return nil, false
	}
	e := &Expiry{Name: o.Resource.Name, Urgent: little}
	until := when(o)
	e.Claim = fmt.Sprintf("Certificate %s expires on %s, in %s", e.Name, until, span(left))
	if planned {
		e.Claim += fmt.Sprintf(", and its renewal is %s late", span(-renew))
		e.Facts = append(e.Facts, Fact{"renewal", "cert-manager wanted to renew it " + span(-renew) + " ago", score.WeightDecisive})
	} else {
		e.Claim += ", and no renewal is planned"
		e.Facts = append(e.Facts, Fact{"renewal", "cert-manager has no time for its renewal", score.WeightPrimary})
	}
	if failed > 0 {
		e.Facts = append(e.Facts, Fact{"failed", fmt.Sprintf("%d attempt(s) to renew it failed", failed), score.WeightStrong})
	}
	if little {
		e.Facts = append(e.Facts, Fact{"left", fmt.Sprintf("valid until %s. That is less than %d%% of its life", until, percent), score.WeightCorroborating})
	}
	if msg := message(o); msg != "" {
		e.Facts = append(e.Facts, Fact{"message", "cert-manager says: " + analyze.Message(msg), score.WeightSupporting})
	}
	if s := Issuer(o); s != "" {
		e.Facts = append(e.Facts, Fact{"issuer", s, score.WeightStrong})
	}
	if by := analyze.PayloadStrings(o.Payload, "used_by"); len(by) > 0 {
		e.Facts = append(e.Facts, Fact{"users", "used by " + strings.Join(by, ", "), score.WeightContextual})
	}
	return e, true
}

// noIssuer reports an issuer that is not there. No waiting helps then.
func noIssuer(o model.Observation) bool { return o.Payload["issuer_state"] == "missing" }

// Issuer says what is wrong with the issuer of a certificate, or "". It is the
// reason why nothing new comes.
func Issuer(o model.Observation) string {
	name, _ := o.Payload["issuer"].(string)
	switch o.Payload["issuer_state"] {
	case "missing":
		return "its issuer " + name + " does not exist"
	case "not-ready":
		s := "its issuer " + name + " is not ready"
		if m, _ := o.Payload["issuer_message"].(string); m != "" {
			s += ": " + analyze.Message(m)
		}
		return s
	}
	return ""
}

func message(o model.Observation) string {
	if s, _ := o.Payload["issue_message"].(string); s != "" {
		return s
	}
	if s, _ := o.Payload["request_message"].(string); s != "" {
		return s
	}
	if s, _ := o.Payload["message"].(string); o.Payload["ready"] == false {
		return s
	}
	return ""
}

// when is the time that a certificate ends.
func when(o model.Observation) string {
	until, _ := o.Payload["not_after"].(string)
	if t, err := time.Parse(time.RFC3339, until); err == nil {
		return t.UTC().Format("2006-01-02 15:04 UTC")
	}
	return until
}

// ExpiredClaim says when a certificate ended.
func ExpiredClaim(o model.Observation) string {
	return fmt.Sprintf("Certificate %s expired on %s", o.Resource.Name, when(o))
}

func span(seconds int64) string {
	switch {
	case seconds >= 2*day:
		return fmt.Sprintf("%d days", seconds/day)
	case seconds >= 2*hour:
		return fmt.Sprintf("%d hours", seconds/hour)
	}
	return analyze.Age(time.Duration(seconds) * time.Second)
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	pods := analyze.FailingPods(in.Observations)
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	for _, o := range in.Observations {
		expired, notIssued := Broken(o)
		if e, soon := Expiring(o); soon && o.Payload["target"] == true {
			// In an investigation of something else it would compete with a real cause.
			c, sev := analyze.NewCase("certificate", e.Name).From(o.ID), model.SevWarning
			for _, f := range e.Facts {
				c.For(f.Key, f.Label, f.Weight)
			}
			if e.Urgent {
				sev = model.SevHigh
			}
			hypotheses = append(hypotheses, c.Hypothesis(e.Claim, model.CatCertificate))
			evidence = append(evidence, c.Evidence()...)
			findings = append(findings, model.Finding{ID: "certificate." + e.Name, Analyzer: a.ID(), Severity: sev, Title: "TLS certificate is not renewed", Description: e.Claim, Timestamp: o.Timestamp})
		}
		if !expired && !notIssued {
			continue
		}
		name := o.Resource.Name
		c := analyze.NewCase("certificate", name).From(o.ID)
		claim := fmt.Sprintf("Certificate %s was never issued", name)
		if expired {
			claim = ExpiredClaim(o)
			c.For("expired", "valid until "+when(o), score.WeightDecisive)
		} else {
			c.For("missing", "cert-manager has not issued it", score.WeightPrimary)
		}
		if msg, _ := o.Payload["message"].(string); msg != "" && o.Payload["ready"] == false {
			c.For("message", "cert-manager: "+analyze.Message(msg), score.WeightSupporting)
		}
		if s := Issuer(o); s != "" {
			c.For("issuer", s, score.WeightStrong)
		}
		if len(pods) > 0 {
			c.From(pods...).Against("pods", "a pod fails as well, and a certificate for clients rarely causes that", score.WeightCorroborating)
		}
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatCertificate))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "certificate." + name, Analyzer: a.ID(), Severity: model.SevHigh, Title: "TLS certificate problem", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

// Package terminating finds pods and namespaces whose deletion does not finish.
// It names what holds them and never suggests to force it.
package terminating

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

func (a *Analyzer) ID() string          { return "terminating" }
func (a *Analyzer) Name() string        { return "Stuck Terminating" }
func (a *Analyzer) StatusLabel() string { return "TERMINATING" }

// Precedence: a pod that is being deleted is not worth diagnosing for its crash.
func (a *Analyzer) Precedence() int { return 7 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

type nsCause struct {
	rank int
	text string
}

var namespaceCause = map[string]nsCause{
	// Without the API that serves them, nobody can list what is left.
	"NamespaceDeletionDiscoveryFailure":           {3, "an API service of the cluster does not answer, so its objects cannot be listed"},
	"NamespaceFinalizersRemaining":                {2, "objects in it wait for a finalizer"},
	"NamespaceContentRemaining":                   {1, "there are still objects in it"},
	"NamespaceDeletionContentFailure":             {1, "there are still objects in it"},
	"NamespaceDeletionGroupVersionParsingFailure": {1, "there are still objects in it"},
}

func (a *Analyzer) Supports(o model.Observation) bool { return o.Kind == "resource.terminating" }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence
	down := map[string]bool{}
	for _, o := range in.Observations {
		if analyze.NodeDown(o) {
			down[o.Resource.Name] = true
		}
	}
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		name := o.Resource.Name
		secs, _ := analyze.PayloadInt64(o.Payload, "overdue_seconds")
		finalizers := analyze.PayloadStrings(o.Payload, "finalizers")
		node, _ := o.Payload["node"].(string)
		c := analyze.NewCase("terminating", name)
		c.For("overdue", fmt.Sprintf("the deletion is overdue by %s", time.Duration(secs)*time.Second), score.WeightPrimary)
		// Kubernetes reports several conditions at once. The most specific one wins:
		// "objects remain" is true whenever a finalizer holds them.
		cause, message, best := "", "", 0
		for _, cond := range analyze.PayloadMaps(o.Payload, "conditions") {
			typ, _ := cond["type"].(string)
			if n := namespaceCause[typ]; n.rank > best {
				best, cause = n.rank, n.text
				message, _ = cond["message"].(string)
			}
		}
		if api, _ := o.Payload["api_service"].(string); api != "" {
			cause = fmt.Sprintf("APIService %s does not work, so its objects cannot be listed", api)
			if why, _ := o.Payload["api_service_problem"].(string); why != "" {
				cause += " (" + analyze.CleanLine(why) + ")"
			}
		}
		switch {
		case cause != "":
			c.For("conditions", "namespace: "+analyze.Short(message, 240), score.WeightDecisive)
		case down[node]:
			cause = fmt.Sprintf("node %s does not answer, so nobody can confirm that the containers stopped", node)
			c.For("node", fmt.Sprintf("node %s is not ready", node), score.WeightSupporting)
		case len(finalizers) > 0:
			cause = "it waits for the finalizer " + strings.Join(finalizers, ", ")
			c.For("finalizers", "finalizer: "+strings.Join(finalizers, ", "), score.WeightDecisive)
		default:
			cause = "the kubelet has not finished stopping it"
			c.Missing("reason")
		}
		claim := fmt.Sprintf("%s is stuck in Terminating: %s", o.Resource, cause)
		hypotheses = append(hypotheses, c.Hypothesis(claim, model.CatTerminating))
		evidence = append(evidence, c.Evidence()...)
		findings = append(findings, model.Finding{ID: "terminating." + name, Analyzer: a.ID(), Severity: model.SevWarning, Title: "Deletion does not finish", Description: claim, Timestamp: o.Timestamp})
	}
	return findings, hypotheses, evidence, nil
}

// Package failedupdate explains an update that Flux or Argo CD could not apply.
// The old pods often still run, so nothing else shows it.
package failedupdate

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

func (a *Analyzer) ID() string          { return "failedupdate" }
func (a *Analyzer) Name() string        { return "Failed Update" }
func (a *Analyzer) StatusLabel() string { return "UPDATEFAILED" }
func (a *Analyzer) Precedence() int     { return 3 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return o.Kind == "gitops.update" }

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	target, failed, ok := analyze.UpdateFacts(in.Observations)
	if !ok {
		return nil, nil, nil, nil
	}
	fault := analyze.FailedUpdate(failed)
	c := analyze.NewCase("failedupdate", target.Resource.Name)
	reason, message := text(failed, "reason"), line(failed)
	if reason == "" {
		reason = "a failure"
	}
	c.For("state", fmt.Sprintf("%s reports %s for %s%s", analyze.UpdateTool(target), reason, failed.Resource, since(failed)), score.WeightPrimary)
	if message != "" {
		weight := score.WeightCorroborating
		if fault.Class == analyze.UpdateOther || fault.Class == analyze.UpdateTimeout {
			weight = score.WeightContextual // it does not say what is wrong
		}
		c.For("message", "message: "+message, weight)
	}
	if failed.Resource != target.Resource {
		c.For("source", fmt.Sprintf("%s takes its content from %s", target.Resource, failed.Resource), score.WeightSupporting)
	}
	if good := text(target, "applied_revision"); good != "" {
		c.For("applied", "the last one that went in is "+analyze.CleanLine(good), score.WeightContextual)
	}
	category, severity := model.CatFailedUpdate, model.SevHigh
	switch fault.Class {
	case analyze.UpdateWaits:
		category, severity = model.CatUpdateWaiting, model.SevWarning
	}
	claim := Claim(failed)
	h := c.Hypothesis(claim, category)
	return []model.Finding{{ID: "failedupdate." + target.Resource.Name, Analyzer: a.ID(), Severity: severity, Title: "An update did not go through", Description: claim, Timestamp: failed.Timestamp}},
		[]model.Hypothesis{h}, c.Evidence(), nil
}

// Hints name what is no fault, and what somebody who looks at the object wants to
// know.
func (a *Analyzer) Hints(obs []model.Observation) []model.EvidenceGap {
	var out []model.EvidenceGap
	for _, o := range obs {
		if o.Kind != "gitops.update" {
			continue
		}
		lastSync, text := text(o, "last_sync"), ""
		switch analyze.UpdateState(o) {
		case "suspended":
			text = fmt.Sprintf("%s is suspended, so no update goes in until somebody resumes it", o.Resource)
		case "progressing":
			text = fmt.Sprintf("%s goes in right now, so it is too early to say whether it works: %s", o.Resource, line(o))
		case "degraded":
			text = fmt.Sprintf("%s is synced, and Argo CD calls it Degraded: something in it is not healthy. kubetective scan names the broken workloads", o.Resource)
		case "out-of-sync":
			text = fmt.Sprintf("%s has automated sync, and a newer revision of Git did not go in. A sync window of the project is one possible reason", o.Resource)
			if at, err := time.Parse(time.RFC3339, lastSync); err == nil {
				text += fmt.Sprintf(". It differs from Git since some time after its last sync, %s", at.Format("2006-01-02 15:04 UTC"))
			}
		case "drifted":
			text = fmt.Sprintf("%s is OutOfSync, and it is not set to sync that by itself. That is no fault", o.Resource)
		}
		if text != "" {
			out = append(out, model.EvidenceGap{Category: "update-state", Expected: "updates of " + o.Resource.String(), Description: text})
		}
	}
	return out
}

func text(o model.Observation, key string) string { s, _ := o.Payload[key].(string); return s }

// line is the message on one line, without addresses.
func line(o model.Observation) string {
	return analyze.CleanLine(strings.Join(strings.Fields(text(o, "message")), " "))
}

func since(o model.Observation) string {
	n, ok := analyze.PayloadInt64(o.Payload, "failing_seconds")
	if !ok || n < 60 {
		return ""
	}
	return ", failing for " + analyze.Age(time.Duration(n)*time.Second)
}

// Claim says in plain words why an update failed.
func Claim(o model.Observation) string {
	f, tool := analyze.FailedUpdate(o), analyze.UpdateTool(o)
	object := "an object"
	if f.Object.Name != "" {
		object = f.Object.String()
	}
	detail := ""
	if f.Detail != "" {
		detail = " " + f.Detail
	}
	message := ""
	if m := line(o); m != "" {
		message = ": " + m
	}
	switch f.Class {
	case analyze.UpdateWaits:
		if on := text(o, "waits_for"); on != "" {
			return fmt.Sprintf("This update waits for %s, which is not ready", on)
		}
		return "This update waits for another one, which is not ready" + message
	case analyze.UpdateHealth:
		if f.Object.Name == "" {
			return "The update was applied, and something in it does not get healthy" + message
		}
		return fmt.Sprintf("The update was applied, and %s does not get healthy", object)
	case analyze.UpdateLogin:
		return tool + " cannot fetch the update, because the login is refused" + message
	case analyze.UpdateUnreachable:
		return tool + " cannot fetch the update, because the source does not answer" + message
	case analyze.UpdateNotFound:
		return tool + " cannot find what the update asks for" + message
	case analyze.UpdateNoSource:
		return "The source of this update is missing or has nothing yet" + message
	case analyze.UpdateValues:
		return "The values for the chart are wrong or missing" + message
	case analyze.UpdateDecrypt:
		return tool + " cannot decrypt a file of the update" + message
	case analyze.UpdateBuild:
		return tool + " cannot build the manifests of the update" + message
	case analyze.UpdateToolDown:
		return tool + " got no manifests, because the part of it that builds them did not answer" + message
	case analyze.UpdateToolFull:
		return tool + " cannot work on the update, because it has a problem with its own disk or memory" + message
	case analyze.UpdateInvalid:
		return fmt.Sprintf("The API server refuses %s of the update, because a field is not valid%s", object, message)
	case analyze.UpdateImmutable:
		return fmt.Sprintf("The update changes a field of %s that cannot change after the object was created%s", object, message)
	case analyze.UpdateForbidden:
		return tool + " lacks a right that the update needs" + message
	case analyze.UpdateProject:
		return "The Argo CD project does not allow what the update asks for" + message
	case analyze.UpdatePolicy:
		return fmt.Sprintf("A rule of the cluster%s refuses %s of the update%s", detail, object, message)
	case analyze.UpdateWebhookDown:
		return fmt.Sprintf("The webhook%s does not answer, so the API server refuses the update%s", detail, message)
	case analyze.UpdateNoKind:
		return "The update uses a kind or a version that the cluster does not have" + message
	case analyze.UpdateTimeout:
		return "The update ran into its timeout" + message
	case analyze.UpdateTest:
		return "The update was applied, and the tests of the chart fail" + message
	case analyze.UpdateLocked:
		return "Another Helm operation still holds this release" + message
	case analyze.UpdateNotSeen:
		return "No controller has looked at this object since it was created"
	}
	return tool + " could not apply the update" + message
}

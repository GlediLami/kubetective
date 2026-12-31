package server

import (
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

const compactFacts = 5

// compact is the short answer of the MCP tool investigate. A model pays for
// every line it reads, and most questions end with the cause and the next step.
type compact struct {
	Target     string         `json:"target"`
	Status     string         `json:"status"`
	Severity   model.Severity `json:"severity,omitempty"`
	Cause      string         `json:"cause,omitempty"`
	Confidence float64        `json:"confidence,omitempty"`
	// Note says why there is no cause: nothing is wrong, nothing was found out,
	// or the target does not exist.
	Note       string     `json:"note,omitempty"`
	Facts      []string   `json:"facts,omitempty"`
	Hint       string     `json:"hint,omitempty"` // a change that may be the cause, without proof, or one that did not arrive
	Who        *model.Who `json:"who,omitempty"`
	Next       string     `json:"next,omitempty"`
	Check      string     `json:"check,omitempty"`
	Cluster    string     `json:"cluster,omitempty"` // the commands do not name it
	NotChecked string     `json:"not_checked,omitempty"`
	RecordID   string     `json:"record_id,omitempty"`
	More       string     `json:"more"`
}

// shared is a result without the owner notes that nobody asked for. An MCP client
// sends what it gets to a model provider.
func shared(res *api.InvestigationResult) *api.InvestigationResult {
	out := *res
	out.Who, out.Observations = res.Who.Shared(), redact.WithoutOwners(res.Observations)
	return &out
}

func compactResult(res *api.InvestigationResult) compact {
	out := compact{
		Who: res.Who, Check: res.Check, Cluster: report.ClusterName(res.Meta), NotChecked: report.NotSeen(res), RecordID: report.RecordName(res), Hint: strings.Join(report.Hints(res), " "),
		More: `Call investigate with detail "full" for all evidence, the other causes, the timeline and the changes.`,
	}
	inc := res.Incident
	if inc == nil {
		return out
	}
	out.Target, out.Status, out.Severity, out.Confidence = inc.Target.String(), string(inc.Status), inc.Severity, inc.Confidence
	for _, l := range report.Facts(res, compactFacts) {
		text := l.Label
		if l.Delta < 0 {
			text = "against it: " + text
		}
		out.Facts = append(out.Facts, text)
	}
	if len(res.Recommendations) > 0 {
		out.Next = res.Recommendations[0].Action
	}
	switch top := score.Top(res.Hypotheses); {
	case top != nil:
		out.Cause = top.Claim
		if inc.Note != "" {
			out.Note = strings.TrimSuffix(inc.Note, ".") + "."
		}
	case report.NotFound(res) != "":
		out.Note = report.NotFound(res)
	case len(inc.Unexplained) > 0:
		out.Note = "Something is broken, and the evidence does not say why."
		out.Facts = inc.Unexplained[:min(compactFacts, len(inc.Unexplained))]
	case inc.Status == model.StatusNoData:
		out.Note = "The target could not be read, so this says nothing about its health."
	case inc.Note != "":
		out.Note = strings.TrimSuffix(inc.Note, ".") + "."
	default:
		out.Note = "Nothing wrong was found in what was checked."
	}
	return out
}

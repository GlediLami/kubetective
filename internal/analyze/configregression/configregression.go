// Package configregression implements the config-regression analyzer: it
// links a change - a git commit touching the workload's manifests or a
// GitOps reconcile - to the incident onset and builds the "configuration
// regression" hypothesis.
//
// This is the analyzer that answers "what changed" with "who changed it and
// why": the commit is the mechanism, its recency before the onset is the
// temporal correlation, ownership makes it contextual.
package configregression

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/timeline"
)

const (
	weightCommit       = score.WeightPrimary       // git commit touching the workload
	weightRecency      = score.WeightStrong        // commit close before the incident onset
	weightGitOps       = score.WeightStrong        // GitOps controller reports trouble around the onset
	weightChange       = score.WeightContextual    // cluster-observed change on the workload
	weightNodePressure = score.WeightSupporting    // contradiction: infrastructure trouble competes with the change
	weightEarlier      = score.WeightCorroborating // contradiction: it was broken before the commit
	weightSymptom      = score.WeightPrimary       // mechanism: the failure follows the change
	weightDiff         = score.WeightSupporting    // the commit changes the setting that failed
	weightRollout      = score.WeightContextual    // the last rollout made the same change
	weightUnrelated    = score.WeightCorroborating // contradiction: the change does not explain the failure
	weightOld          = score.WeightContextual    // contradiction: the workload ran for a while after the commit
)

// maxRegressionAge is how far before the onset a commit still counts as a
// plausible regression trigger.
const maxRegressionAge = 30 * time.Minute

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string   { return "configregression" }
func (a *Analyzer) Name() string { return "Configuration Regression" }

// This analyzer never claims the incident status card: explains why a workload broke, not what state it is in.
func (a *Analyzer) StatusLabel() string { return "" }
func (a *Analyzer) Precedence() int     { return 0 }

// Supports activates on anything that signals a behavior change: git commits,
// GitOps reconciles, or cluster changes (deployment.state).
func (a *Analyzer) Supports(o model.Observation) bool {
	switch o.Kind {
	case "git.commit", "gitops.state", "deployment.state":
		return true
	}
	return false
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	onset := timeline.FirstFailure(in.Observations)

	// Symptom: is anything actually wrong on this workload? A regression
	// hypothesis is only meaningful when the workload is failing.
	if !hasSymptom(in.Observations) {
		return nil, nil, nil, nil
	}

	// Relevant changes: commits/GitOps state on the failing resources.
	all := map[string][]model.Observation{}   // resource → its commits
	gitops := map[string]model.Observation{}  // resource → gitops state
	changes := map[string]model.Observation{} // resource → newest deployment.state
	for _, o := range in.Observations {
		key := o.Resource.String()
		switch o.Kind {
		case "git.commit":
			all[key] = append(all[key], o)
		case "gitops.state":
			// An app that only manages a Service or ConfigMap next to the
			// workload is context. Its trouble is about something else.
			if o.Payload["context"] != true {
				gitops[key] = o
			}
		case "deployment.state":
			if cur, ok := changes[key]; !ok || o.Timestamp.After(cur.Timestamp) {
				changes[key] = o
			}
		}
	}

	commits := map[string]model.Observation{} // resource → the commit to blame
	verdicts := map[string]verdict{}
	for key, list := range all {
		if c, v := pick(list, failures(in.Observations, list[0].Resource), onset); c != nil {
			commits[key], verdicts[key] = *c, v
		}
	}

	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence

	// One hypothesis per affected resource (not per observation).
	keys := map[string]bool{}
	for k := range commits {
		keys[k] = true
	}
	for k := range gitops {
		keys[k] = true
	}
	for k := range changes {
		keys[k] = true
	}
	// All changed resources (deployment.state) for name-overlap resolution:
	// a gitops object "checkout-app" relates to the change on "checkout".
	var changedResources []model.ResourceRef
	for _, o := range in.Observations {
		if o.Kind == "deployment.state" && o.Payload["context"] != true {
			changedResources = append(changedResources, o.Resource)
		}
	}
	hasRelatedChange := func(r model.ResourceRef) bool {
		// The collector says what the object manages. Records from before v1.6.1
		// do not, so there the names have to do.
		if g := gitops[r.String()]; g.Payload["match"] != nil {
			managed := analyze.PayloadStrings(g.Payload, "workloads")
			for _, c := range changedResources {
				if slices.Contains(managed, c.Name) {
					return true
				}
			}
			return false
		}
		for _, c := range changedResources {
			if c.Namespace != r.Namespace {
				continue
			}
			if c.Name == r.Name || strings.Contains(r.Name, c.Name) || strings.Contains(c.Name, r.Name) {
				return true
			}
		}
		return false
	}
	// Node-level pressure is an infrastructure explanation competing with the
	// change hypothesis.
	nodePressure := false
	for _, o := range in.Observations {
		if o.Kind == "node.condition" && o.Payload["status"] == "True" {
			if t, _ := o.Payload["type"].(string); t == "MemoryPressure" || t == "DiskPressure" || t == "PIDPressure" {
				nodePressure = true
				break
			}
		}
	}

	// Sorted, because a map walk would let equal scores swap places between
	// two runs over the same recording.
	for _, key := range sortedKeys(keys) {
		// A change is only a cause when something points at it: a commit, or a
		// GitOps controller that reports trouble. "The workload exists and is
		// failing" is true of every investigation.
		_, hasCommit := commits[key]
		if !hasCommit && !gitopsTroubled(gitops[key]) {
			continue
		}
		// A commit cannot cause what happened before it.
		failedBefore := false
		if hasCommit {
			at := commits[key].Timestamp.Add(-clockSkew)
			first, last := terminations(in.Observations, commits[key].Resource)
			if !last.IsZero() && last.Before(at) {
				continue
			}
			failedBefore = !first.IsZero() && first.Before(at)
		}
		var terms []score.EvidenceTerm
		var evs []model.Evidence

		// Git commit evidence: the strongest regression signal.
		var commit *model.Observation
		if c, ok := commits[key]; ok {
			commit = &c
		}
		res := model.ResourceRef{}
		if commit != nil {
			res = commit.Resource
		} else if g, ok := gitops[key]; ok {
			res = g.Resource
		} else if ch, ok := changes[key]; ok {
			res = ch.Resource
		}
		if commit != nil {
			sha, _ := commit.Payload["sha"].(string)
			msg, _ := commit.Payload["message"].(string)
			e := model.Evidence{
				ID:     fmt.Sprintf("configregression.%s.commit", resName(res)),
				Claim:  "git commit touching the workload",
				Weight: weightCommit, Strength: 1.0,
			}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: fmt.Sprintf("commit %s: %s", sha, firstLine(msg)), Weight: weightCommit, Strength: 1.0, Polarity: +1})

			// Recency: commit close before the onset is the regression trigger.
			if !onset.IsZero() {
				age := onset.Sub(commit.Timestamp)
				if age >= 0 && age <= maxRegressionAge {
					eRec := model.Evidence{
						ID:     fmt.Sprintf("configregression.%s.recency", resName(res)),
						Claim:  "commit immediately before the incident",
						Weight: weightRecency, Strength: 1.0,
					}
					evs = append(evs, eRec)
					terms = append(terms, score.EvidenceTerm{ID: eRec.ID, Label: fmt.Sprintf("commit %d min before onset", int(age.Minutes())), Weight: weightRecency, Strength: 1.0, Polarity: +1})
				}
			}
		}

		// GitOps state evidence (only when it indicates trouble).
		if g, ok := gitops[key]; ok && gitopsTroubled(g) {
			cond, _ := g.Payload["condition"].(string)
			if cond == "" { // the controller gave no message, so name the state it reports
				health, _ := g.Payload["health"].(string)
				sync, _ := g.Payload["sync"].(string)
				cond = strings.Join(strings.Fields(health+" "+sync), ", ")
			}
			e := model.Evidence{
				ID:     fmt.Sprintf("configregression.%s.gitops", resName(res)),
				Claim:  "GitOps controller reports a problem",
				Weight: weightGitOps, Strength: 1.0,
			}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: fmt.Sprintf("gitops: %s", cond), Weight: weightGitOps, Strength: 1.0, Polarity: +1})
		}

		// Cluster-observed change on the workload itself (name-overlap
		// tolerant: a gitops object may be named checkout-app while the
		// deployment is checkout).
		if _, ok := changes[key]; ok || hasRelatedChange(res) {
			e := model.Evidence{
				ID:     fmt.Sprintf("configregression.%s.change", resName(res)),
				Claim:  "workload changed around the incident",
				Weight: weightChange, Strength: 1.0,
			}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "workload observed changed in window", Weight: weightChange, Strength: 1.0, Polarity: +1})
		}

		if failedBefore {
			e := model.Evidence{
				ID:     fmt.Sprintf("configregression.%s.earlier", resName(res)),
				Claim:  "the workload failed before the commit too",
				Weight: weightEarlier, Strength: 1.0,
			}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "contradicting: the workload failed before the commit too", Weight: weightEarlier, Strength: 1.0, Polarity: -1})
		}

		// Mechanism: the failure follows the change. This is what makes the
		// regression hypothesis the *explanation* rather than a coincidence:
		// change applied → symptom observed, temporally ordered.
		diffText := ""
		if commit != nil && !failedBefore {
			diffText = analyze.Short(analyze.ChangeText(*commit), 160)
			add := func(k, claim, label string, w float64, polarity int) {
				e := model.Evidence{ID: fmt.Sprintf("configregression.%s.%s", resName(res), k), Claim: claim, Weight: w, Strength: 1.0}
				evs = append(evs, e)
				terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: label, Weight: w, Strength: 1.0, Polarity: polarity})
			}
			switch verdicts[key] {
			case explains:
				add("diff", "the commit changes the setting that failed", "the diff explains the failure: "+diffText, weightDiff, +1)
			case unrelated:
				add("unrelated", "the change does not explain the failure", "contradicting: the diff does not explain this failure: "+diffText, weightUnrelated, -1)
			}
			if deployed(in.Observations, *commit, res.Name) {
				add("rollout", "the last rollout made the same change", "the last rollout made the same change", weightRollout, +1)
			}
		}
		// A change that cannot cause the failure is not its mechanism, even when
		// the failure came after it.
		down := ""
		if commit != nil && !failedBefore && verdicts[key] != explains {
			down = calledServiceDown(in.Observations, res)
		}
		if down != "" {
			e := model.Evidence{ID: fmt.Sprintf("configregression.%s.upstream", resName(res)), Claim: "a service this workload calls is down", Weight: weightUnrelated, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "contradicting: service " + down + ", which this workload calls, is down, and the commit does not explain that", Weight: weightUnrelated, Strength: 1.0, Polarity: -1})
		}
		// Time is the only link of a commit whose diff says nothing. A workload
		// that ran on for longer than the window has cut that link, unless the
		// commit was rolled out later.
		old := commit != nil && !failedBefore && !onset.IsZero() && verdicts[key] != explains &&
			onset.Sub(commit.Timestamp) > maxRegressionAge && !rolledOutNear(in.Observations, res.Name, onset)
		if old {
			label := fmt.Sprintf("contradicting: the commit is %s older than the failure, and no rollout came in between", age(onset.Sub(commit.Timestamp)))
			e := model.Evidence{ID: fmt.Sprintf("configregression.%s.old", resName(res)), Claim: "the commit is too old to be linked by time", Weight: weightOld, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: label, Weight: weightOld, Strength: 1.0, Polarity: -1})
		}
		if !failedBefore && verdicts[key] != unrelated && down == "" && !old {
			eSymptom := model.Evidence{
				ID:     fmt.Sprintf("configregression.%s.symptom", resName(res)),
				Claim:  "failure observed after the change",
				Weight: weightSymptom, Strength: 1.0,
			}
			evs = append(evs, eSymptom)
			terms = append(terms, score.EvidenceTerm{ID: eSymptom.ID, Label: "mechanism: failure follows the change", Weight: weightSymptom, Strength: 1.0, Polarity: +1})
		}

		missing := 0
		if commit == nil {
			missing = 1 // no git evidence - regression claim rests on weaker signals
		}

		// Node pressure is an infrastructure explanation that owes nothing to the
		// change: a workload failing on a starved node would fail whatever its
		// config said.
		if nodePressure {
			eNode := model.Evidence{
				ID:          fmt.Sprintf("configregression.%s.nodepressure", resName(res)),
				Claim:       "node-level pressure - the failure has an infrastructure explanation",
				Contradicts: []string{},
				Weight:      weightNodePressure, Strength: 0.8,
			}
			evs = append(evs, eNode)
			terms = append(terms, score.EvidenceTerm{ID: eNode.ID, Label: "contradicting: node under pressure (infrastructure, not the change)", Weight: weightNodePressure, Strength: 0.8, Polarity: -1})
		}

		claim := "Configuration regression: a change preceded the incident"
		if commit != nil {
			sha, _ := commit.Payload["sha"].(string)
			msg, _ := commit.Payload["message"].(string)
			claim = fmt.Sprintf("Configuration regression: commit %s (%s) preceded the failure", sha, firstLine(msg))
			if verdicts[key] == explains && diffText != "" {
				claim += ". It changed " + diffText
			}
		}
		findings = append(findings, model.Finding{
			ID:          fmt.Sprintf("configregression.%s", resName(res)),
			Analyzer:    a.ID(),
			Severity:    model.SevHigh,
			Title:       "Configuration regression suspected",
			Description: claim,
			Timestamp:   timestampOf(commit, gitops[key], changes[key]),
		})

		h := model.Hypothesis{
			ID:       fmt.Sprintf("configregression.%s", resName(res)),
			Claim:    claim,
			Category: model.CatConfig,
			Status:   model.StatusLikely,
			Score:    breakdown(terms, missing),
		}
		for _, e := range evs {
			h.Evidence = append(h.Evidence, e.ID)
		}
		if missing > 0 {
			h.Missing = append(h.Missing, fmt.Sprintf("configregression.%s.commit", resName(res)))
		}
		hypotheses = append(hypotheses, h)
		evidence = append(evidence, evs...)
	}
	return findings, hypotheses, evidence, nil
}

// hasSymptom reports whether the workload is failing (a regression claim
// needs a symptom to explain).
func hasSymptom(obs []model.Observation) bool {
	for _, o := range obs {
		switch o.Kind {
		case "container.terminated":
			if o.Payload["reason"] != "Completed" {
				return true
			}
		case "container.waiting":
			return true
		case "pod.state":
			phase, _ := o.Payload["phase"].(string)
			if phase == "Pending" {
				return true
			}
		}
	}
	return false
}

func gitopsTroubled(o model.Observation) bool {
	cond, _ := o.Payload["condition"].(string)
	if strings.Contains(cond, "False") || strings.Contains(cond, "Failed") {
		return true
	}
	health, _ := o.Payload["health"].(string)
	return health == "Degraded" || health == "Missing"
}

// clockSkew is how far the clocks of a laptop and a node may differ.
const clockSkew = time.Minute

// terminations returns the first and the last recorded crash of the pods of a
// workload. Waiting states carry the start time of the pod and not the time of
// a failure, so they do not count.
func terminations(obs []model.Observation, workload model.ResourceRef) (first, last time.Time) {
	for _, o := range obs {
		if o.Kind != "container.terminated" || o.Payload["reason"] == "Completed" || o.Resource.Namespace != workload.Namespace ||
			(o.Resource.Name != workload.Name && !strings.HasPrefix(o.Resource.Name, workload.Name+"-")) {
			continue
		}
		if first.IsZero() || o.Timestamp.Before(first) {
			first = o.Timestamp
		}
		if o.Timestamp.After(last) {
			last = o.Timestamp
		}
	}
	return first, last
}

// rolledOutNear reports whether the workload got a new revision shortly before
// the failure. A commit can wait for hours until somebody deploys it.
func rolledOutNear(obs []model.Observation, workload string, onset time.Time) bool {
	for _, o := range obs {
		if o.Kind != "rollout.changed" || (o.Resource.Name != workload && !strings.HasPrefix(workload, o.Resource.Name+"-")) {
			continue
		}
		if d := onset.Sub(o.Timestamp); d >= -clockSkew && d <= maxRegressionAge {
			return true
		}
	}
	return false
}

func age(d time.Duration) string {
	if d < 2*time.Hour {
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
	if d < 48*time.Hour {
		return fmt.Sprintf("%d hours", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func resName(r model.ResourceRef) string { return r.Name }

// timestampOf picks the newest relevant timestamp for the finding.
func timestampOf(commit *model.Observation, gitops, change model.Observation) (t time.Time) {
	pick := func(o model.Observation) {
		if o.Timestamp.After(t) {
			t = o.Timestamp
		}
	}
	if commit != nil {
		pick(*commit)
	}
	if !gitops.Timestamp.IsZero() {
		pick(gitops)
	}
	if !change.Timestamp.IsZero() {
		pick(change)
	}
	return t
}

func firstLine(s string) string {
	if i := strings.Index(s, "\n"); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}

func breakdown(terms []score.EvidenceTerm, missing int) *model.ScoreBreakdown {
	bd := score.Breakdown(model.Hypothesis{}, terms, missing)
	return &bd
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string {
	return fmt.Sprintf("%s: %s", f.Title, f.Description)
}

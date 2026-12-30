package configregression

import (
	"fmt"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/timeline"
)

// gitopsFact is what a GitOps object says about a change of the workload.
type gitopsFact struct {
	label  string
	claim  string
	weight float64
	// before says that the change came shortly before the failure. Without it
	// the failure cannot be said to follow the change.
	before bool
}

const changePreceded = "Configuration regression: a change preceded the incident"

// readGitOps returns nil when the object shows no change. Bad health is none: a
// workload that crashes makes its own app Degraded, whatever the reason.
func readGitOps(obs []model.Observation, g model.Observation) *gitopsFact {
	if g.Payload["match"] == nil {
		return readOldGitOps(g)
	}
	kind, _ := g.Payload["kind"].(string)
	name := "Flux " + kind + " " + g.Resource.Name
	if g.Payload["controller"] == "argocd" {
		name = "Argo CD application " + g.Resource.Name
	}
	workloads := analyze.PayloadStrings(g.Payload, "workloads")
	own := ofWorkloads(obs, workloads)
	onset := timeline.FirstFailure(own)

	if d := deployBefore(g, own, onset); d != nil {
		what := name + " deployed " + d.revision + " " + minutes(onset.Sub(d.started)) + " before the failure"
		return &gitopsFact{label: what, claim: changePreceded + ". " + what, weight: weightGitOps, before: true}
	}
	switch g.Payload["workload_sync"] {
	case "SyncFailed":
		what := name + " could not apply " + strings.Join(workloads, ", ")
		return &gitopsFact{label: what, claim: "Configuration regression: " + what, weight: weightGitOps}
	case "OutOfSync":
		what := strings.Join(workloads, ", ") + " differs from Git, says " + name
		for _, w := range workloads {
			if !onset.IsZero() && rolledOutNear(obs, w, onset) {
				return &gitopsFact{label: what + ", and it was changed shortly before the failure", claim: changePreceded + ". " + what, weight: weightGitOps, before: true}
			}
		}
		// Many workloads differ all the time, for example in their replicas.
		return &gitopsFact{label: what, claim: "Configuration regression: " + what, weight: score.WeightSupporting}
	}
	return nil
}

// readOldGitOps reads a record from before v1.6.1. It has the state of the whole
// app and no times, so trouble still counts as a change, but health alone does not.
func readOldGitOps(g model.Observation) *gitopsFact {
	cond, _ := g.Payload["condition"].(string)
	health, _ := g.Payload["health"].(string)
	sync, _ := g.Payload["sync"].(string)
	failed := (strings.Contains(cond, "False") || strings.Contains(cond, "Failed")) && !strings.Contains(strings.ToLower(cond), "health check failed")
	if !failed && (sync != "OutOfSync" || health != "Degraded" && health != "Missing") {
		return nil
	}
	if cond == "" { // the controller gave no message, so name the state it reports
		cond = strings.Join(strings.Fields(health+" "+sync), ", ")
	}
	return &gitopsFact{label: "gitops: " + cond, claim: changePreceded, weight: weightGitOps, before: true}
}

// ofWorkloads keeps the facts about the pods of the managed workloads.
func ofWorkloads(obs []model.Observation, workloads []string) []model.Observation {
	pods := map[string]bool{}
	for changed := true; changed; { // pod, ReplicaSet, Deployment
		changed = false
		for _, o := range obs {
			owner, _ := o.Payload["owner_name"].(string)
			if o.Kind == "resource.owner" && !pods[o.Resource.Name] && (pods[owner] || contains(workloads, owner)) {
				pods[o.Resource.Name], changed = true, true
			}
		}
	}
	var out, all []model.Observation
	for _, o := range obs {
		if o.Resource.Kind == "pod" {
			all = append(all, o)
		}
		if o.Resource.Kind == "pod" && (pods[o.Resource.Name] || contains(workloads, o.Resource.Name)) {
			out = append(out, o)
		}
	}
	// The owner chain ends early for a CronJob or the custom resource of an
	// operator. Then the pods are those of the target.
	if len(out) == 0 {
		return all
	}
	return out
}

type deploy struct {
	started  time.Time
	revision string
}

// deployBefore finds a deploy that ended at most maxRegressionAge before the
// failure. A pod that is older than the deploy was not made by it, so one of the
// broken pods has to be newer.
func deployBefore(g model.Observation, own []model.Observation, onset time.Time) *deploy {
	if onset.IsZero() {
		return nil
	}
	for _, m := range analyze.PayloadMaps(g.Payload, "deploys") {
		text := func(k string) string { s, _ := m[k].(string); return s }
		started, err := time.Parse(time.RFC3339, text("started"))
		if err != nil || started.After(onset.Add(clockSkew)) {
			continue
		}
		if finished, err := time.Parse(time.RFC3339, text("finished")); err == nil && onset.Sub(finished) > maxRegressionAge {
			continue
		}
		for _, o := range own {
			if o.Kind == "pod.state" && !o.Timestamp.Before(started.Add(-clockSkew)) {
				rev := "a new revision"
				if r := text("revision"); r != "" {
					rev = "revision " + analyze.Short(r, 40)
				}
				return &deploy{started, rev}
			}
		}
	}
	return nil
}

func minutes(d time.Duration) string {
	switch n := int(d.Minutes()); {
	case n < 1:
		return "less than a minute"
	case n == 1:
		return "1 minute"
	default:
		return fmt.Sprintf("%d minutes", n)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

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
	// proven says that the workload itself shows the change.
	proven bool
}

const changePreceded = "Configuration regression: a change preceded the incident"

// readGitOps returns nil when the object shows no change. Bad health is none: a
// workload that crashes makes its own app Degraded, whatever the reason.
func readGitOps(obs []model.Observation, g model.Observation) *gitopsFact {
	if g.Payload["match"] == nil {
		return readOldGitOps(g)
	}
	name := appName(g)
	workloads := analyze.PayloadStrings(g.Payload, "workloads")
	own := ofWorkloads(obs, workloads)
	onset := timeline.FirstFailure(own)

	for _, d := range deploysBefore(g, onset) {
		if d.changed(obs, own, workloads) {
			what := name + " deployed " + d.revision + " " + minutes(onset.Sub(d.started)) + " before the failure"
			return &gitopsFact{label: what, claim: changePreceded + ". " + what, weight: weightGitOps, before: true, proven: true}
		}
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
	started, ended time.Time
	revision       string
}

// helmTakes is how long Helm may need to apply a release. It keeps only the start,
// and hooks run first. Five minutes is its default timeout.
const helmTakes = 5 * time.Minute

// deploysBefore lists the deploys that ended at most maxRegressionAge before the
// failure, newest first.
func deploysBefore(g model.Observation, onset time.Time) []deploy {
	if onset.IsZero() {
		return nil
	}
	var out []deploy
	for _, m := range analyze.PayloadMaps(g.Payload, "deploys") {
		text := func(k string) string { s, _ := m[k].(string); return s }
		started, err := time.Parse(time.RFC3339, text("started"))
		if err != nil || started.After(onset.Add(clockSkew)) {
			continue
		}
		ended, err := time.Parse(time.RFC3339, text("finished"))
		if err != nil {
			ended = onset // it still runs
		}
		if g.Payload["kind"] == "HelmRelease" {
			ended = started.Add(helmTakes)
		}
		if onset.Sub(ended) > maxRegressionAge {
			continue
		}
		rev := "a new revision"
		if r := text("revision"); r != "" {
			rev = "revision " + analyze.Short(r, 40)
		}
		out = append(out, deploy{started, ended, rev})
	}
	return out
}

// changed asks the workload itself for proof: a broken pod runs a version that was
// made during the deploy. That a pod is new proves nothing. A drain, a scale-up
// and every run of a CronJob make one.
func (d deploy) changed(obs, own []model.Observation, workloads []string) bool {
	hashes, jobs := brokenVersions(obs, own)
	during := func(o model.Observation, key string) bool {
		s, _ := o.Payload[key].(string)
		t, err := time.Parse(time.RFC3339, s)
		return err == nil && !t.Before(d.started.Add(-clockSkew)) && !t.After(d.ended.Add(clockSkew))
	}
	for _, o := range obs {
		switch o.Kind {
		case "deployment.state", "workload.state":
			hash, _ := o.Payload["revision_hash"].(string)
			if o.Payload["context"] != true && contains(workloads, o.Resource.Name) && hashes[hash] && during(o, "version_created") {
				return true
			}
		case "job.state":
			if !jobs[o.Resource.Name] {
				continue
			}
			if contains(workloads, o.Resource.Name) && during(o, "created") {
				return true
			}
			// A run of a CronJob that differs from the run before it. The change
			// came between the two, and so did the deploy.
			last, _ := o.Payload["changed_after"].(string)
			made, _ := o.Payload["created"].(string)
			from, errFrom := time.Parse(time.RFC3339, last)
			to, errTo := time.Parse(time.RFC3339, made)
			if errFrom == nil && errTo == nil && d.ended.After(from) && d.started.Before(to) {
				return true
			}
		}
	}
	return false
}

// brokenVersions returns the versions and the Jobs that the broken pods belong to.
func brokenVersions(obs, own []model.Observation) (hashes, jobs map[string]bool) {
	broken := map[string]bool{}
	for _, o := range own {
		if hasSymptom([]model.Observation{o}) {
			broken[o.Resource.Name] = true
		}
	}
	hashes, jobs = map[string]bool{}, map[string]bool{}
	for _, o := range own {
		if hash, _ := o.Payload["revision_hash"].(string); o.Kind == "pod.state" && hash != "" && broken[o.Resource.Name] {
			hashes[hash] = true
		}
	}
	for _, o := range obs {
		if name, _ := o.Payload["owner_name"].(string); o.Kind == "resource.owner" && o.Payload["owner_kind"] == "Job" && broken[o.Resource.Name] {
			jobs[name] = true
		}
	}
	return hashes, jobs
}

// Hints names a deploy shortly before the failure that nothing proves to have
// changed the workload. It can still be the cause: a ConfigMap, a Secret or a
// rollback leaves no new version behind. That is for the reader to check, so it is
// no hypothesis and gets no advice to roll back.
func (a *Analyzer) Hints(obs []model.Observation) []model.EvidenceGap {
	if !hasSymptom(obs) {
		return nil
	}
	var out []model.EvidenceGap
	for _, g := range obs {
		if g.Kind != "gitops.state" || g.Payload["match"] == nil || g.Payload["context"] == true {
			continue
		}
		workloads := analyze.PayloadStrings(g.Payload, "workloads")
		own := ofWorkloads(obs, workloads)
		onset := timeline.FirstFailure(own)
		near := deploysBefore(g, onset)
		if f := readGitOps(obs, g); len(near) == 0 || f != nil && f.before {
			continue
		}
		d, what := near[0], strings.Join(workloads, ", ")
		out = append(out, model.EvidenceGap{
			Category: "unverified-deploy",
			Expected: fmt.Sprintf("whether %s changed %s", appName(g), what),
			// The doubt comes first, because a model gets this text shortened.
			Description: fmt.Sprintf("a hint, not a proven cause: %s deployed %s %s before the failure. Nothing shows that it changed %s",
				appName(g), d.revision, minutes(onset.Sub(d.started)), what),
		})
	}
	return out
}

// appName names the object as its tool does. The namespace tells two Argo CD
// applications with one name apart.
func appName(g model.Observation) string {
	if g.Payload["controller"] == "argocd" {
		if ns, _ := g.Payload["app_namespace"].(string); ns != "" && ns != "argocd" {
			return "Argo CD application " + ns + "/" + g.Resource.Name
		}
		return "Argo CD application " + g.Resource.Name
	}
	kind, _ := g.Payload["kind"].(string)
	return "Flux " + kind + " " + g.Resource.Name
}

// better picks between two applications with the same name and destination: the one
// that shows a change, and the stronger evidence.
func better(a, b *gitopsFact) bool {
	switch {
	case a == nil || b == nil:
		return a != nil
	case a.before != b.before:
		return a.before
	}
	return a.weight > b.weight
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

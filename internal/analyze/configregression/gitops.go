package configregression

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/analyze/failedupdate"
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

	if d := changedBy(obs, g); d != nil {
		what := name + " " + d.text() + " " + minutes(onset.Sub(d.started)) + " before the failure"
		return &gitopsFact{label: what, claim: changePreceded + ". " + what, weight: weightGitOps, before: true, proven: true}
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
	pods := podsOf(obs, workloads)
	var out, all []model.Observation
	for _, o := range obs {
		if o.Resource.Kind == "pod" {
			all = append(all, o)
			if pods[o.Resource.Name] {
				out = append(out, o)
			}
		}
	}
	// The owner chain ends early for a CronJob or the custom resource of an
	// operator. Then the pods are those of the target.
	if len(out) == 0 {
		return all
	}
	return out
}

// podsOf returns the workloads and everything that they own.
func podsOf(obs []model.Observation, workloads []string) map[string]bool {
	owned := map[string]bool{}
	for _, w := range workloads {
		owned[w] = true
	}
	for changed := true; changed; { // pod, ReplicaSet, Deployment
		changed = false
		for _, o := range obs {
			owner, _ := o.Payload["owner_name"].(string)
			if o.Kind == "resource.owner" && !owned[o.Resource.Name] && owned[owner] {
				owned[o.Resource.Name], changed = true, true
			}
		}
	}
	return owned
}

type deploy struct {
	started, ended time.Time
	revision       string // short, and empty when it is not certain
	upTo           string // the newest commit that it can be, when that is all that is known
}

// unsure forgets the revision, because the deploy may be another one.
func (d *deploy) unsure() { d.revision, d.upTo = "", "" }

func (d deploy) text() string {
	switch {
	case d.revision != "":
		return "deployed revision " + d.revision
	case d.upTo != "":
		return "deployed revision " + d.upTo + " or an earlier one with the same manifests"
	}
	return "deployed a change"
}

// near says that the deploy ended at most maxRegressionAge before the failure.
func (d deploy) near(onset time.Time) bool {
	return !onset.IsZero() && !d.started.After(onset.Add(clockSkew)) && onset.Sub(d.ended) <= maxRegressionAge
}

// helmTakes is how long Helm may need to apply a release. It keeps only the start,
// and hooks run first. Five minutes is its default timeout.
const helmTakes = 5 * time.Minute

// deploysOf lists the deploys, the one that started last first.
func deploysOf(g model.Observation, onset time.Time) []deploy {
	var out []deploy
	for _, m := range analyze.PayloadMaps(g.Payload, "deploys") {
		started, ended := timeOf(m, "started"), timeOf(m, "finished")
		if started.IsZero() {
			continue
		}
		if ended.IsZero() {
			ended = onset // it still runs
		}
		if g.Payload["kind"] == "HelmRelease" {
			ended = started.Add(helmTakes)
		}
		rev, _ := m["revision"].(string)
		d := deploy{started: started, ended: ended, revision: analyze.ShortRevision(rev)}
		// A commit that came after the failure must not be named as its cause.
		if seen := timeOf(m, "latest_at"); !seen.IsZero() && !seen.After(onset) {
			rev, _ := m["latest_revision"].(string)
			d.upTo = analyze.ShortRevision(rev)
		}
		out = append(out, d)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].started.After(out[j].started) })
	return out
}

func timeOf(m map[string]any, key string) time.Time {
	s, _ := m[key].(string)
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

// changedBy asks the workload itself for proof: a broken pod runs a version that
// was made during a deploy. That a pod is new proves nothing. A drain, a scale-up
// and every run of a CronJob make one. It returns nil without proof, or when the
// deploy was not shortly before the failure.
func changedBy(obs []model.Observation, g model.Observation) *deploy {
	workloads := analyze.PayloadStrings(g.Payload, "workloads")
	own := ofWorkloads(obs, workloads)
	onset := timeline.FirstFailure(own)
	deploys := deploysOf(g, onset)
	hashes, jobs := brokenVersions(obs, own)
	for _, o := range obs {
		var d *deploy
		switch o.Kind {
		case "deployment.state", "workload.state":
			hash, _ := o.Payload["revision_hash"].(string)
			if o.Payload["context"] != true && contains(workloads, o.Resource.Name) && hashes[hash] {
				d = madeDuring(deploys, timeOf(o.Payload, "version_created"))
			}
		case "job.state":
			if !jobs[o.Resource.Name] {
				continue
			}
			created := timeOf(o.Payload, "created")
			if contains(workloads, o.Resource.Name) {
				d = madeDuring(deploys, created)
			}
			if after := timeOf(o.Payload, "changed_after"); d == nil && !after.IsZero() {
				d = between(deploys, after, created)
			}
		}
		if d != nil && d.near(onset) {
			return d
		}
	}
	return nil
}

// controllerLag is how long the Deployment controller may take after a sync to
// create the ReplicaSet.
const controllerLag = 3 * time.Second

// madeDuring finds the deploy that made a version: the last one that started
// before it. Syncs can follow each other within seconds, and a later one that
// changed something else must not be named.
func madeDuring(deploys []deploy, made time.Time) *deploy {
	if made.IsZero() {
		return nil
	}
	for i, d := range deploys {
		if d.started.After(made) {
			continue
		}
		if made.After(d.ended.Add(clockSkew)) {
			break
		}
		if i+1 < len(deploys) && deploys[i+1].started.Equal(d.started) && deploys[i+1].text() != d.text() {
			d.unsure() // one of the two
		}
		if made.After(d.ended.Add(controllerLag)) {
			d.unsure() // it had ended, so a later one can be missing from the list
		}
		return &d
	}
	// The clocks of the tool and of the API server can differ. The deploy before
	// this one can be missing from the list, so the revision is not certain.
	for i := len(deploys) - 1; i >= 0; i-- {
		if d := deploys[i]; d.started.After(made) && !d.started.After(made.Add(clockSkew)) {
			d.unsure()
			return &d
		}
	}
	return nil
}

// between finds the deploy between two runs of a CronJob that differ. With more
// than one, nothing says which of them made the change.
func between(deploys []deploy, from, to time.Time) *deploy {
	var found *deploy
	for _, d := range deploys {
		if !d.ended.After(from) || !d.started.Before(to) {
			continue
		}
		if found != nil {
			found.unsure()
			return found
		}
		found = &d
	}
	return found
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

// Hints names what may matter and is not proven to be a cause.
func (a *Analyzer) Hints(obs []model.Observation) []model.EvidenceGap {
	broken := hasSymptom(obs)
	var out []model.EvidenceGap
	for _, g := range obs {
		if g.Kind != "gitops.state" || g.Payload["match"] == nil || g.Payload["context"] == true {
			continue
		}
		fact := readGitOps(obs, g)
		if h := unprovenDeploy(obs, g); broken && h != nil && (fact == nil || !fact.before) {
			out = append(out, *h)
		}
		if h := notApplied(g); h != nil && (!broken || fact == nil) {
			out = append(out, *h)
		}
	}
	return out
}

// unprovenDeploy names a deploy shortly before the failure that nothing proves to
// have changed the workload. It can still be the cause: a ConfigMap, a Secret or a
// rollback leaves no new version behind. That is for the reader to check, so it is
// no hypothesis and gets no advice to roll back.
func unprovenDeploy(obs []model.Observation, g model.Observation) *model.EvidenceGap {
	workloads := analyze.PayloadStrings(g.Payload, "workloads")
	onset := timeline.FirstFailure(ofWorkloads(obs, workloads))
	for _, d := range deploysOf(g, onset) {
		if !d.near(onset) {
			continue
		}
		what := strings.Join(workloads, ", ")
		return &model.EvidenceGap{
			Category: analyze.GapHint,
			Expected: fmt.Sprintf("whether %s changed %s", appName(g), what),
			// The doubt comes first, because a model gets this text shortened.
			Description: fmt.Sprintf(analyze.HintPrefix+"%s %s %s before the failure. Nothing shows that it changed %s",
				appName(g), d.text(), minutes(onset.Sub(d.started)), what),
		}
	}
	return nil
}

// notApplied says that the newest change did not arrive. The workload can be
// healthy then, and still run something older than what is in Git.
func notApplied(g model.Observation) *model.EvidenceGap {
	if g.Payload["controller"] == "argocd" {
		return syncFailed(g)
	}
	why := failedUpdate(g)
	if g.Payload["controller"] != "flux" || why == "" {
		return nil
	}
	return &model.EvidenceGap{
		Category:    analyze.GapNotApplied,
		Expected:    fmt.Sprintf("the newest change of %s, which failed", appName(g)),
		Description: fmt.Sprintf("the newest change of %s failed, so what runs can be older than what is in Git: %s", appName(g), why),
	}
}

// failedUpdate says why an update failed, in the words of an investigation of the
// update itself. It is empty when the update went in, also if a health check then
// failed.
func failedUpdate(g model.Observation) string {
	if p, _ := g.Payload["update"].(map[string]any); p != nil {
		o := model.Observation{Kind: "gitops.update", Resource: g.Resource, Payload: p}
		if class := analyze.FailedUpdate(o).Class; class == analyze.UpdateHealth || class == analyze.UpdateNotSeen {
			return ""
		}
		return failedupdate.Claim(o)
	}
	// A record from before v1.7 has only the text of the condition.
	cond, _ := g.Payload["condition"].(string)
	why, failed := strings.CutPrefix(cond, "Ready:False (")
	if !failed || strings.Contains(strings.ToLower(why), "health check failed") {
		return ""
	}
	return strings.TrimSuffix(why, ")")
}

func syncFailed(g model.Observation) *model.EvidenceGap {
	why, _ := g.Payload["sync_error"].(string)
	if why == "" && g.Payload["workload_sync"] != "SyncFailed" {
		return nil
	}
	if why != "" {
		why = ": " + why
	}
	return &model.EvidenceGap{
		Category:    analyze.GapNotApplied,
		Expected:    fmt.Sprintf("the last sync of %s, which failed", appName(g)),
		Description: fmt.Sprintf("the last sync of %s failed, so what runs can be older than what is in Git%s", appName(g), why),
	}
}

// Manager is an object of Flux or Argo CD that can undo a change made by hand.
type Manager struct {
	Name     string // as a reader would look for it
	Revision string // the one that broke the workload, when that is certain
}

// ManagerOf returns the object that manages one of the workloads or pods, or nil.
func ManagerOf(obs []model.Observation, names ...string) *Manager {
	for _, g := range obs {
		if g.Kind != "gitops.state" || g.Payload["match"] == nil || g.Payload["context"] == true {
			continue
		}
		owned := podsOf(obs, analyze.PayloadStrings(g.Payload, "workloads"))
		for _, n := range names {
			if !owned[n] && n != g.Resource.Name {
				continue
			}
			m := &Manager{Name: appName(g)}
			if d := changedBy(obs, g); d != nil {
				m.Revision = d.revision
			}
			return m
		}
	}
	return nil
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

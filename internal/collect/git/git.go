// Package git implements the Git collector: it reads a local repository and
// emits git.commit observations for commits that touched manifests matching
// the investigation's target (workload name), with what changed in them. This is the "who changed it and
// why" half of the config-regression story.
//
// The collector is optional and failure-tolerant: no repository configured or
// an unreadable repo becomes a gap, never a failed investigation.
package git

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"

	gitgo "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/collect/manifest"
	"github.com/GlediLami/kubetective/internal/model"
)

// maxCommits caps the walk (large repositories).
const maxCommits = 200

// Collector reads one git repository.
type Collector struct {
	repoPath string
	// lookback bounds the walk to commits landing at most this long before the
	// investigation window opens — a config regression precedes its incident,
	// so the interesting commits sit just before Window.Start.
	lookback time.Duration
	// now is the clock used only when the request carries no window. Injectable
	// so tests never depend on wall time.
	now func() time.Time
}

var _ collect.Collector = (*Collector)(nil)

// New creates a collector for a local git checkout.
func New(repoPath string) *Collector {
	return &Collector{repoPath: repoPath, lookback: 48 * time.Hour}
}

// WithClock overrides the fallback clock (tests).
func (c *Collector) WithClock(now func() time.Time) *Collector {
	c.now = now
	return c
}

func (c *Collector) ID() string { return "git" }

// cutoff is the oldest commit time worth walking to. It is anchored to the
// investigation window rather than wall time: an incident replayed a week
// later must still surface the commits that caused it. Only a request with no
// window at all falls back to the clock.
func (c *Collector) cutoff(scope *collect.ScopePlan) time.Time {
	if scope != nil && !scope.Window.Start.IsZero() {
		return scope.Window.Start.Add(-c.lookback)
	}
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	return now().Add(-c.lookback)
}

// Collect walks the repository's history and emits git.commit observations
// for commits whose changed files match the target workload.
func (c *Collector) Collect(_ context.Context, scope *collect.ScopePlan) ([]model.Observation, []model.SourceRef, error) {
	if c.repoPath == "" {
		return nil, nil, nil
	}
	repo, err := gitgo.PlainOpen(c.repoPath)
	if err != nil {
		return nil, nil, err
	}
	ref, err := repo.Head()
	if err != nil {
		return nil, nil, err
	}
	iter, err := repo.Log(&gitgo.LogOptions{From: ref.Hash()})
	if err != nil {
		return nil, nil, err
	}
	defer iter.Close()

	refs := []model.SourceRef{{System: "git", Query: "git log --name-only (matching target)"}}
	cutoff := c.cutoff(scope)
	var obs []model.Observation

	count := 0
	err = iter.ForEach(func(commit *object.Commit) error {
		count++
		if count > maxCommits || commit.Committer.When.Before(cutoff) {
			return storer.ErrStop
		}
		// Commits landing after the incident window closed cannot have caused
		// it. Skip, don't stop: git log walks newest-first, so older (relevant)
		// commits are still ahead.
		if scope != nil && !scope.Window.End.IsZero() && commit.Committer.When.After(scope.Window.End) {
			return nil
		}
		// Which target workloads could this commit have touched? Stats =
		// changed files vs first parent (the diff, not the whole tree).
		stats, err := commit.Stats()
		if err != nil {
			return nil
		}
		files := make([]string, 0, len(stats))
		for _, s := range stats {
			files = append(files, s.Name)
		}
		diffs := diffsOf(commit, files, scope)
		targets := matchingTargets(scope, files)
		for _, t := range scope.Targets {
			// A file that defines the workload counts, whatever its name is.
			if diffs[t].Workload && !contains(targets, t) {
				targets = append(targets, t)
			}
		}
		if len(targets) == 0 {
			return nil
		}
		short := commit.Hash.String()[:8]
		for _, t := range targets {
			payload := map[string]any{
				"sha":      short,
				"author":   commit.Author.Name,
				"email":    commit.Author.Email,
				"message":  commit.Message,
				"files":    files,
				"workload": t.Name,
			}
			if d := diffs[t]; d.Read {
				payload["diff_read"], payload["changes"] = true, d.Changes
			}
			obs = append(obs, collect.NewObservation(
				"git.commit",
				model.SourceRef{System: "git", Query: "git log --name-only (matching target)"},
				commit.Committer.When.UTC(),
				t,
				payload,
				1.0,
			))
		}
		return nil
	})
	if err != nil && err != storer.ErrStop {
		return obs, refs, err
	}
	return obs, refs, nil
}

const (
	maxDiffFiles = 20
	maxFileSize  = 1 << 20
)

// diffsOf compares the manifests a commit changed with their version before it.
// Read is only true when every changed manifest could be compared: with one
// unreadable file, "nothing changed" would be a guess.
func diffsOf(commit *object.Commit, files []string, scope *collect.ScopePlan) map[model.ResourceRef]manifest.Diff {
	out := map[model.ResourceRef]manifest.Diff{}
	var parent *object.Commit // nil for the first commit, where every file is new
	if commit.NumParents() > 0 {
		var err error
		if parent, err = commit.Parent(0); err != nil {
			return out // a shallow clone ends here
		}
	}
	names := map[string]bool{}
	for _, n := range workloadNames(scope) {
		names[n] = true
	}
	all, n := true, 0
	for _, f := range files {
		if ext := strings.ToLower(path.Ext(f)); ext != ".yaml" && ext != ".yml" {
			continue
		}
		if n++; n > maxDiffFiles {
			all = false
			break
		}
		before, ok1 := content(parent, f)
		after, ok2 := content(commit, f)
		for _, t := range scope.Targets {
			d := manifest.Compare(before, after, names, t.Namespace)
			// A file about something else says nothing about this target.
			if !d.Workload && len(matchingTargets(&collect.ScopePlan{Targets: []model.ResourceRef{t}, Prior: scope.Prior}, []string{f})) == 0 {
				continue
			}
			cur := out[t]
			cur.Workload = cur.Workload || d.Workload
			cur.Changes = append(cur.Changes, d.Changes...)
			cur.Read = true
			out[t] = cur
			all = all && ok1 && ok2 && d.Read
		}
	}
	if !all || n == 0 {
		for t, d := range out {
			d.Read = len(d.Changes) > 0
			out[t] = d
		}
	}
	return out
}

// content reads a file of a commit. A file that does not exist is empty.
func content(c *object.Commit, name string) ([]byte, bool) {
	if c == nil {
		return nil, true
	}
	f, err := c.File(name)
	if err != nil {
		return nil, errors.Is(err, object.ErrFileNotFound)
	}
	if f.Size > maxFileSize {
		return nil, false
	}
	s, err := f.Contents()
	return []byte(s), err == nil
}

func contains(list []model.ResourceRef, r model.ResourceRef) bool {
	for _, x := range list {
		if x == r {
			return true
		}
	}
	return false
}

// workloadNames collects the workload names relevant to the investigation:
// explicit targets plus owner-chain names from prior observations (a pod
// target api-abc is owned by deployment api → manifests name the workload,
// not the pod).
func workloadNames(scope *collect.ScopePlan) []string {
	seen := map[string]bool{}
	var out []string
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, strings.ToLower(name))
	}
	for _, t := range scope.Targets {
		add(t.Name)
	}
	for _, o := range scope.Prior {
		if o.Kind == "pod.state" {
			add(str(o.Payload, "owner_name"))
		}
		if o.Kind == "resource.owner" {
			add(str(o.Payload, "owner_name"))
		}
		if o.Kind == "deployment.state" {
			add(o.Resource.Name)
		}
	}
	return out
}

func str(p map[string]any, key string) string {
	if p == nil {
		return ""
	}
	if s, ok := p[key].(string); ok {
		return s
	}
	return ""
}

// matchingTargets reports which scope targets a set of changed files plausibly
// touch: a manifest whose basename contains the workload name (deployment
// checkout → checkout.yaml, checkout-deployment.yaml, kustomization for
// dirs named checkout/...). Also matches files under a directory named after
// the workload.
func matchingTargets(scope *collect.ScopePlan, files []string) []model.ResourceRef {
	names := workloadNames(scope)
	var out []model.ResourceRef
	for _, t := range scope.Targets {
		if t.Name == "" {
			continue
		}
		name := strings.ToLower(t.Name)
		for _, f := range files {
			lower := strings.ToLower(f)
			base := strings.ToLower(path.Base(f))
			if matches(base, lower, name, names) {
				out = append(out, t)
				break
			}
		}
	}
	return out
}

// matches reports whether a file plausibly belongs to the target: its
// basename contains the target name or any derived workload name, or the path
// contains a /<workload>/ directory segment.
func matches(base, lower, targetName string, workloadNames []string) bool {
	if strings.Contains(base, targetName) || strings.Contains(lower, "/"+targetName+"/") {
		return true
	}
	for _, n := range workloadNames {
		if n != "" && (strings.Contains(base, n) || strings.Contains(lower, "/"+n+"/")) {
			return true
		}
	}
	return false
}

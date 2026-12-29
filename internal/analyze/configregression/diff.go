package configregression

import (
	"sort"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

// verdict says how well the content of a commit explains the failure.
type verdict int

const (
	noop      verdict = iota // the workload is the same before and after
	unrelated                // it changes something that cannot cause this failure
	unknown                  // no diff, or a change that could cause anything
	explains                 // it changes the setting that failed
)

// change is one entry of the "changes" of a commit.
type change struct{ field, from, to string }

func changesOf(o model.Observation) []change {
	var out []change
	for _, c := range analyze.PayloadMaps(o.Payload, "changes") {
		get := func(k string) string { s, _ := c[k].(string); return s }
		out = append(out, change{get("field"), get("from"), get("to")})
	}
	return out
}

// lowered compares two quantities. "none" is no limit, so setting one lowers it.
func (c change) lowered() (down, ok bool) {
	if c.to == "none" || c.from == c.to {
		return false, true
	}
	to, ok2 := analyze.ParseBytes(c.to)
	if c.from == "none" {
		return true, ok2
	}
	from, ok1 := analyze.ParseBytes(c.from)
	return to < from, ok1 && ok2
}

// open lists the changes that can cause any kind of failure. New code or a new
// setting may crash, use more memory or answer a probe late.
var open = map[string]bool{
	"image": true, "env": true, "env sources": true, "command or arguments": true, "config key": true,
	"container added": true, "workload added": true, "workload": true, "value": true,
}

// failures names what the workload suffers from, in the terms explainedBy knows.
func failures(obs []model.Observation, workload model.ResourceRef) map[string]bool {
	out := map[string]bool{}
	for _, o := range obs {
		if o.Resource.Namespace != workload.Namespace || (o.Resource.Name != workload.Name && !strings.HasPrefix(o.Resource.Name, workload.Name+"-")) {
			continue
		}
		reason, _ := o.Payload["reason"].(string)
		last, _ := o.Payload["last_reason"].(string)
		switch o.Kind {
		case "container.terminated", "container.waiting":
			if reason == "OOMKilled" || last == "OOMKilled" {
				out["oom"] = true
				continue
			}
			switch reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull":
				out["image"] = true
			case "CreateContainerConfigError":
				out["config"] = true
			case "CreateContainerError", "RunContainerError", "StartError", "ContainerCannotRun":
				out["start"] = true
			case "Completed", "", "Pending", "ContainerCreating", "PodInitializing":
			case "CrashLoopBackOff":
				if last == "StartError" || last == "ContainerCannotRun" {
					out["start"] = true
				} else {
					out["crash"] = true
				}
			default:
				out["crash"] = true
			}
		case "event.recorded":
			switch reason {
			case "Unhealthy":
				out["probe"] = true
			case "FailedScheduling":
				out["schedule"] = true
			case "FailedMount":
				out["config"] = true
			}
		}
	}
	// An OOM kill also shows as a crash loop. The kill is the failure.
	if out["oom"] || out["start"] {
		delete(out, "crash")
	}
	return out
}

func explainedBy(failure string, c change) bool {
	down, sized := c.lowered()
	switch failure {
	case "oom":
		return c.field == "memory limit" && down && sized
	case "image":
		return c.field == "image"
	case "config":
		return c.field == "env" || c.field == "env sources" || c.field == "volumes" || c.field == "volume mounts" || c.field == "security context"
	case "start":
		return c.field == "command or arguments" || c.field == "image" || c.field == "volume mounts" || c.field == "security context"
	case "probe":
		return c.field == "probes" || c.field == "ports" || (c.field == "cpu limit" && down && sized)
	case "schedule":
		raised := sized && !down && c.to != "none" && c.from != c.to
		return c.field == "scheduling rules" || c.field == "volumes" || ((c.field == "memory request" || c.field == "cpu request") && raised)
	case "crash":
		return false // an exit code does not say which setting was wrong
	}
	return false
}

// possible reports a change that may have caused the failure, without a setting
// that names it.
func possible(failure string, c change) bool {
	if failure == "image" {
		return c.field == "service account" || c.field == "container added" || c.field == "workload added" || c.field == "workload"
	}
	if open[c.field] {
		return true
	}
	return failure == "crash" && (c.field == "security context" || c.field == "volumes" || c.field == "volume mounts" || c.field == "service account" || c.field == "ports")
}

// judge weighs the content of a commit against the failures of the workload.
func judge(commit model.Observation, failing map[string]bool) verdict {
	if commit.Payload["diff_read"] != true {
		return unknown
	}
	changes := changesOf(commit)
	if len(changes) == 0 {
		return noop
	}
	if len(failing) == 0 {
		return unknown
	}
	best := unrelated
	for f := range failing {
		for _, c := range changes {
			switch {
			case explainedBy(f, c):
				return explains
			case possible(f, c):
				best = unknown
			}
		}
	}
	return best
}

// pick chooses the commit to blame: one that explains the failure and is recent
// enough, else the newest that could have caused it, else the newest unrelated
// one. Commits that change nothing in the workload are left out.
func pick(commits []model.Observation, failing map[string]bool, onset time.Time) (*model.Observation, verdict) {
	rank := func(o model.Observation, v verdict) int {
		if v == explains {
			if age := onset.Sub(o.Timestamp); !onset.IsZero() && (age < -clockSkew || age > maxRegressionAge) {
				return int(unknown)
			}
		}
		return int(v)
	}
	var best *model.Observation
	bestV := noop
	for i := range commits {
		v := judge(commits[i], failing)
		if v == noop {
			continue
		}
		if best == nil || rank(commits[i], v) > rank(*best, bestV) || (rank(commits[i], v) == rank(*best, bestV) && commits[i].Timestamp.After(best.Timestamp)) {
			best, bestV = &commits[i], v
		}
	}
	return best, bestV
}

// deployed reports whether the last rollout made a change the commit also made.
func deployed(obs []model.Observation, commit model.Observation, workload string) bool {
	made := map[string]bool{}
	for _, c := range analyze.PayloadMaps(commit.Payload, "changes") {
		made[key(c)] = true
	}
	for _, o := range obs {
		if o.Kind != "rollout.changed" || (o.Resource.Name != workload && !strings.HasPrefix(workload, o.Resource.Name+"-")) {
			continue
		}
		for _, c := range analyze.PayloadMaps(o.Payload, "changes") {
			if made[key(c)] {
				return true
			}
		}
	}
	return false
}

func key(c map[string]any) string {
	var b strings.Builder
	for _, k := range []string{"container", "field", "from", "to", "image_from", "image_to", "env"} {
		s, _ := c[k].(string)
		b.WriteString(s + "|")
	}
	return b.String()
}

// calledServiceDown names a service that a pod of the workload calls and that is
// down or blocked. The failure then has a cause of its own.
func calledServiceDown(obs []model.Observation, workload model.ResourceRef) string {
	prefix := "pod/" + workload.Namespace + "/" + workload.Name
	names := []string{}
	for pod, d := range analyze.DeadDependencies(obs) {
		if pod == prefix || strings.HasPrefix(pod, prefix+"-") {
			names = append(names, d[0].Service)
		}
	}
	for pod, b := range analyze.BlockedDependencies(obs) {
		if pod == prefix || strings.HasPrefix(pod, prefix+"-") {
			names = append(names, b[0].Service)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return names[0]
}

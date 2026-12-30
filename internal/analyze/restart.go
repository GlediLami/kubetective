package analyze

import (
	"fmt"
	"slices"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// Restart is a container that crashed once and is fine since then. That is worth a
// line, and nothing is broken now. A second restart makes it a crash loop.
type Restart struct {
	Pod               model.ResourceRef
	Container, Reason string
	ExitCode          int64
	Up                time.Duration
	Line              string // the last error in the log before the crash
	fact              string
}

// RestartedOnce finds these containers. A container that has just started may crash
// again, so it has to run for as long as a start may take.
func RestartedOnce(obs []model.Observation) []Restart {
	type container struct{ pod, name string }
	up, line := map[container]int64{}, map[container]string{}
	for _, o := range obs {
		at := container{o.Resource.String(), str(o.Payload, "container")}
		switch o.Kind {
		case "container.running":
			if s, ok := PayloadInt64(o.Payload, "running_seconds"); ok && o.Payload["ready"] == true && s >= StartupGrace {
				up[at] = s
			}
		case "log.snippet":
			if o.Payload["previous"] == true {
				var ok bool
				if line[at], ok = ErrorLine(o); !ok {
					line[at] = LastLine(o)
				}
			}
		}
	}
	var out []Restart
	for _, o := range obs {
		at := container{o.Resource.String(), str(o.Payload, "container")}
		n, _ := PayloadInt64(o.Payload, "restarts")
		if o.Kind != "container.terminated" || o.Payload["previous"] != true || str(o.Payload, "reason") == "Completed" || n != 1 || up[at] == 0 {
			continue
		}
		code, _ := PayloadInt64(o.Payload, "exit_code")
		out = append(out, Restart{Pod: o.Resource, Container: at.name, Reason: str(o.Payload, "reason"), ExitCode: code, Up: time.Duration(up[at]) * time.Second, Line: line[at], fact: o.ID})
	}
	return out
}

// Text says what happened, in the past tense. A log line goes only where logs may go.
func (r Restart) Text(log bool) string {
	why := fmt.Sprintf("exit code %d", r.ExitCode)
	if r.Reason != "" {
		why = r.Reason + ", " + why
	}
	s := fmt.Sprintf("Container %s of %s restarted once, %s ago (%s). It runs and is ready since then", r.Container, r.Pod, Age(r.Up), why)
	if log && r.Line != "" {
		s += fmt.Sprintf(". Before that it logged: %q", CleanLine(r.Line))
	}
	return s
}

// RestartNote is one line for all of them, or "".
func RestartNote(obs []model.Observation, log bool) string {
	list := RestartedOnce(obs)
	if len(list) == 0 {
		return ""
	}
	s := list[0].Text(log)
	if n := len(list) - 1; n > 0 {
		s += fmt.Sprintf(". %d more container(s) restarted once too", n)
	}
	return s
}

// BrokenNow is Symptoms without the crash of a container that is fine since then.
// The rules still read that crash, because it can point at what is broken around it.
func BrokenNow(obs []model.Observation) []Symptom {
	over := map[string]bool{}
	for _, r := range RestartedOnce(obs) {
		over[r.fact] = true
	}
	return slices.DeleteFunc(Symptoms(obs), func(s Symptom) bool { return s.fact != "" && over[s.fact] })
}

// aroundKinds are facts about something else than the container. When a verdict rests
// on one of them, what made the container crash can still be there.
var aroundKinds = []string{"dependency.state", "service.state", "node.condition", "node.capacity", "node.state", "node.pods", "volume.usage", "network.dns", "pvc.state", "hpa.state",
	"webhook.state", "certificate.state", "route.state", "customresource.state", "gitops.state", "gitops.update"}

// OnlyPast reports whether a verdict is about such a crash and nothing else.
func OnlyPast(top *model.Hypothesis, evidence []model.Evidence, obs []model.Observation) bool {
	if len(BrokenNow(obs)) > 0 {
		return false
	}
	over := map[string]bool{}
	for _, r := range RestartedOnce(obs) {
		over[r.fact] = true
	}
	around := map[string]bool{}
	for _, o := range obs {
		around[o.ID] = slices.Contains(aroundKinds, o.Kind)
	}
	past := false
	for _, e := range evidence {
		if !slices.Contains(top.Evidence, e.ID) {
			continue
		}
		for _, id := range e.Facts {
			if around[id] {
				return false
			}
			past = past || over[id]
		}
	}
	return past
}

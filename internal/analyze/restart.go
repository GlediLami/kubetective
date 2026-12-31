package analyze

import (
	"fmt"
	"slices"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// Comeback says what past restarts mean for a container that runs and is ready.
type Comeback int

const (
	// NotBack is a container that has not run for long enough to tell.
	NotBack Comeback = iota
	// Settled is history: it crashed once, or it runs for longer than any pause of a
	// crash loop.
	Settled
	// Recovering can be a crash loop between two crashes. The kubelet waits up to
	// five minutes before a restart, and forgets the count after ten good ones.
	Recovering
	// Recurring crashes again and again over a long life, with hours of work between.
	Recurring
)

const (
	oftenRestarts = 5
	oftenAge      = 3 * time.Hour  // before that it is one bad start
	oftenEvery    = 24 * time.Hour // less often is a node that restarts now and then
)

// CameBack judges a ready container by the count of its restarts, how long it runs
// since the last one, and the age of its pod. The count alone says nothing about now.
func CameBack(restarts int64, up, age time.Duration) Comeback {
	switch {
	case restarts < 1 || up < StartupGrace*time.Second:
		return NotBack
	case often(restarts, age):
		return Recurring
	case restarts > 1 && up < settledAfter*time.Second:
		return Recovering
	}
	return Settled
}

func often(restarts int64, age time.Duration) bool {
	return restarts >= oftenRestarts && age >= oftenAge && age/time.Duration(restarts) <= oftenEvery
}

// StillCounts reports whether a crash is recent enough to be worth a look: inside of
// the window, or not older than two rounds of a container that crashes regularly. One
// that crashes every hour would otherwise be missed by every second scan.
func StillCounts(restarts int64, ago, age, window time.Duration) bool {
	return ago >= 0 && (ago < window || often(restarts, age) && ago <= 2*age/time.Duration(restarts))
}

// Restart is a container that crashed and is ready since then.
type Restart struct {
	Pod               model.ResourceRef
	Container, Reason string
	ExitCode          int64
	Count             int64
	Up                time.Duration
	Age               time.Duration // of the pod, 0 when a record does not say
	State             Comeback
	Line              string // the last error in the log before the crash
	fact              string
}

// PastRestarts finds these containers, those that can fail again first.
func PastRestarts(obs []model.Observation) []Restart {
	type container struct{ pod, name string }
	up, line := map[container]int64{}, map[container]string{}
	for _, o := range obs {
		at := container{o.Resource.String(), str(o.Payload, "container")}
		switch o.Kind {
		case "container.running":
			if s, ok := PayloadInt64(o.Payload, "running_seconds"); ok && o.Payload["ready"] == true {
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
		if o.Kind != "container.terminated" || o.Payload["previous"] != true || str(o.Payload, "reason") == "Completed" {
			continue
		}
		at := container{o.Resource.String(), str(o.Payload, "container")}
		n, _ := PayloadInt64(o.Payload, "restarts")
		age, _ := PayloadInt64(o.Payload, "pod_age_seconds")
		code, _ := PayloadInt64(o.Payload, "exit_code")
		r := Restart{Pod: o.Resource, Container: at.name, Reason: str(o.Payload, "reason"), ExitCode: code, Count: n,
			Up: time.Duration(up[at]) * time.Second, Age: time.Duration(age) * time.Second, Line: line[at], fact: o.ID}
		if r.State = CameBack(r.Count, r.Up, r.Age); r.State != NotBack {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b Restart) int { return int(b.State) - int(a.State) })
	return out
}

// CanComeBack reports a container that is worth a warning although it is ready now.
func (r Restart) CanComeBack() bool { return r.State == Recovering || r.State == Recurring }

// Text says what happened, in the past tense. A log line goes only where logs may go.
func (r Restart) Text(log bool) string {
	why := fmt.Sprintf("exit code %d", r.ExitCode)
	if r.Reason != "" {
		why = r.Reason + ", " + why
	}
	s := fmt.Sprintf("Container %s of %s ", r.Container, r.Pod)
	switch {
	case r.State == Recurring:
		s += fmt.Sprintf("restarted %d times in %s, the last time %s ago (%s). It runs and is ready since then, and it can fail again", r.Count, Age(r.Age), Age(r.Up), why)
	case r.State == Recovering:
		s += fmt.Sprintf("recovered %s ago, after %d restarts (%s). It runs and is ready since then, and the failure can come back", Age(r.Up), r.Count, why)
	case r.Count > 1:
		s += fmt.Sprintf("restarted %d times, the last time %s ago (%s). It runs and is ready since then", r.Count, Age(r.Up), why)
	default:
		s += fmt.Sprintf("restarted once, %s ago (%s). It runs and is ready since then", Age(r.Up), why)
	}
	if log && r.Line != "" {
		s += fmt.Sprintf(". Before that it logged: %q", CleanLine(r.Line))
	}
	return s
}

// RestartNote is one line for all of them, or "". warn is set when one of them can
// fail again.
func RestartNote(obs []model.Observation, log bool) (note string, warn bool) {
	list := PastRestarts(obs)
	if len(list) == 0 {
		return "", false
	}
	note = list[0].Text(log)
	if n := len(list) - 1; n > 0 {
		note += fmt.Sprintf(". %d more container(s) restarted too", n)
	}
	return note, list[0].CanComeBack()
}

// BrokenNow is Symptoms without the crash of a container that is fine since then.
// The rules still read that crash, because it can point at what is broken around it.
func BrokenNow(obs []model.Observation) []Symptom {
	over := map[string]bool{}
	for _, r := range PastRestarts(obs) {
		over[r.fact] = true
	}
	return slices.DeleteFunc(Symptoms(obs), func(s Symptom) bool { return s.fact != "" && over[s.fact] })
}

// aroundKinds are facts about something else than the container. When a verdict rests
// on one of them, what made the container crash can still be there.
var aroundKinds = []string{"dependency.state", "service.state", "node.condition", "node.capacity", "node.state", "node.pods", "volume.usage", "network.dns", "network.hostdns", "pvc.state", "hpa.state",
	"webhook.state", "certificate.state", "route.state", "customresource.state", "gitops.state", "gitops.update"}

// OnlyPast reports whether a verdict is about such a crash and nothing else.
func OnlyPast(top *model.Hypothesis, evidence []model.Evidence, obs []model.Observation) bool {
	if len(BrokenNow(obs)) > 0 {
		return false
	}
	over := map[string]bool{}
	started := map[string]time.Time{} // the last start in each pod that came back
	for _, r := range PastRestarts(obs) {
		over[r.fact], started[r.Pod.String()] = true, time.Time{}
	}
	for _, o := range obs {
		if at, back := started[o.Resource.String()]; back && o.Kind == "container.running" && o.Timestamp.After(at) {
			started[o.Resource.String()] = o.Timestamp
		}
	}
	around := map[string]bool{}
	for _, o := range obs {
		around[o.ID] = slices.Contains(aroundKinds, o.Kind)
		// A probe that failed until the last start was up is over too. A later one is not.
		if at, back := started[o.Resource.String()]; back && o.Kind == "event.recorded" && str(o.Payload, "type") != "Normal" {
			over[o.ID] = !o.Timestamp.After(at.Add(StartupGrace * time.Second))
			around[o.ID] = !over[o.ID]
		}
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

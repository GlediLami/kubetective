package analyze

import (
	"slices"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

const (
	// settledAfter is how long a restarted container must run before its past
	// counts as over. The kubelet resets its back-off after the same time.
	settledAfter = 600
	// justNow is the age below which a warning about a healthy pod can be the
	// first sign of the next failure.
	justNow = 2 * time.Minute
)

// startReasons are the events of a pod on its way up. They are over as soon as
// its containers run.
var startReasons = map[string]bool{
	"FailedScheduling": true, "NotTriggerScaleUp": true,
	"FailedMount": true, "FailedAttachVolume": true, "FailedMapVolume": true,
	"FailedCreatePodSandBox": true, "NetworkNotReady": true,
	"Failed": true, "ErrImageNeverPull": true, "InspectFailed": true,
}

// presence is what a record says about the state of a pod now.
type presence struct {
	known, up, waiting, notReady, gate bool
	restarted                          bool // and not yet settled
	node                               string
	began, created, now                time.Time
}

func presences(obs []model.Observation) map[string]*presence {
	out := map[string]*presence{}
	at := func(o model.Observation) *presence {
		key := o.Resource.String()
		if out[key] == nil {
			out[key] = &presence{}
		}
		return out[key]
	}
	for _, o := range obs {
		if o.Resource.Kind != "pod" {
			continue
		}
		switch o.Kind {
		case "resource.owner":
			at(o).created = o.Timestamp
		case "pod.state":
			p := at(o)
			phase := str(o.Payload, "phase")
			p.known, p.node, p.gate = true, str(o.Payload, "node"), len(ClosedGates(o)) > 0
			p.up = phase == "Running" || phase == "Succeeded"
		case "container.running", "container.completed", "container.terminated":
			p := at(o)
			if o.Timestamp.After(p.began) {
				p.began = o.Timestamp
			}
			if o.Kind == "container.terminated" && o.Payload["previous"] != true && str(o.Payload, "reason") != "Completed" {
				p.notReady = true
			}
			if o.Kind != "container.running" {
				continue
			}
			restarts, _ := PayloadInt64(o.Payload, "restarts")
			up, timed := PayloadInt64(o.Payload, "running_seconds")
			p.notReady = p.notReady || o.Payload["ready"] != true // older records do not say
			p.restarted = p.restarted || restarts > 0 && (!timed || up < settledAfter)
			if now := o.Timestamp.Add(time.Duration(up) * time.Second); timed && now.After(p.now) {
				p.now = now
			}
		case "container.waiting":
			at(o).waiting = true
		}
	}
	return out
}

// over reports whether the present state of the pod shows that the trouble of
// this event has passed.
func (p *presence) over(o model.Observation) bool {
	reason, msg := str(o.Payload, "reason"), str(o.Payload, "message")
	healthy := p.up && !p.waiting && !p.notReady && !p.gate
	switch {
	case !p.known || str(o.Payload, "type") == "Normal" && !probeKill(o):
		return false
	// A pod of the same name was there before, as in a StatefulSet. What it went
	// through says nothing about this one. An eviction can still explain why the
	// new pod is not up.
	case o.Timestamp.Before(p.created) && (healthy || reason != "Evicted"):
		return true
	case reason == "FailedScheduling" || reason == "NotTriggerScaleUp":
		return p.up || p.node != ""
	case startReasons[reason] || reason == "BackOff" && strings.Contains(msg, "pulling image"):
		return p.up && !p.waiting || !p.began.IsZero() && !p.waiting && !o.Timestamp.After(p.began)
	case strings.HasPrefix(msg, "Readiness probe"):
		return healthy && !p.restarted
	}
	return healthy && !p.restarted && !p.now.IsZero() && p.now.Sub(o.Timestamp) >= justNow
}

// Current leaves out the events whose trouble is over. An event is history: it
// stays in the window after the pod came up, and is a cause only while the state
// of the pod still shows the problem. Without a state, the event counts. A probe that fails
// while the pod may still start is no trouble yet.
func Current(obs []model.Observation) []model.Observation {
	starting := Startups(obs)
	out := present(obs)
	if len(starting) == 0 {
		return out
	}
	return slices.DeleteFunc(out, func(o model.Observation) bool {
		_, ok := starting[o.Resource.String()]
		return ok && o.Kind == "event.recorded" && str(o.Payload, "type") != "Normal"
	})
}

func present(obs []model.Observation) []model.Observation {
	pods := presences(obs)
	out := make([]model.Observation, 0, len(obs))
	for _, o := range obs {
		if p := pods[o.Resource.String()]; o.Kind == "event.recorded" && p != nil && p.over(o) {
			continue
		}
		out = append(out, o)
	}
	return out
}

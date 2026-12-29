// Package timeline merges observations into a deduplicated, time-sorted,
// anchored timeline. The anchor is the onset: the earliest failure in the
// record - everything is rendered relative to it
// (t-14m, t+3m) so replays read identically across timezones.
package timeline

import (
	"sort"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// FirstFailure returns the time of the earliest container that ended or could
// not start. It is the onset of the incident, and zero when nothing of that
// kind was observed. Every part of the engine that says "before the onset" must
// use this one definition.
func FirstFailure(observations []model.Observation) time.Time {
	return earliest(observations, func(o model.Observation) bool {
		return (o.Kind == "container.terminated" || o.Kind == "container.waiting") && o.Payload["reason"] != "Completed"
	})
}

// onset picks what the timeline is anchored at. A pod's start is not a failure,
// so it counts only when the record holds no sign of one.
func onset(observations []model.Observation) time.Time {
	if t := FirstFailure(observations); !t.IsZero() {
		return t
	}
	for _, match := range []func(model.Observation) bool{
		func(o model.Observation) bool { return o.Kind == "event.recorded" && o.Payload["type"] == "Warning" },
		func(o model.Observation) bool { return o.Kind == "pod.state" },
		func(model.Observation) bool { return true },
	} {
		if t := earliest(observations, match); !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

func earliest(observations []model.Observation, match func(model.Observation) bool) time.Time {
	var first time.Time
	for _, o := range observations {
		if !o.Timestamp.IsZero() && match(o) && (first.IsZero() || o.Timestamp.Before(first)) {
			first = o.Timestamp
		}
	}
	return first
}

// Build merges, dedups (by Observation.ID), sorts, and anchors observations.
// Zero-timestamp observations are skipped: they carry no temporal information
// and would corrupt the anchor (defense against data-quality issues).
func Build(observations []model.Observation) []model.TimelineEvent {
	// Dedup by ID, keep the first occurrence (identical facts).
	seen := make(map[string]bool, len(observations))
	events := make([]model.TimelineEvent, 0, len(observations))
	for _, o := range observations {
		if seen[o.ID] || o.Timestamp.IsZero() {
			continue
		}
		seen[o.ID] = true
		events = append(events, model.TimelineEvent{Observation: o})
	}

	// Sort by timestamp; same-timestamp events are unordered (clock skew is
	// surfaced as a gap upstream, never silently trusted here).
	sort.SliceStable(events, func(i, j int) bool {
		return events[i].Observation.Timestamp.Before(events[j].Observation.Timestamp)
	})
	if len(events) == 0 {
		return nil
	}

	// A fact from before the incident, such as a node condition from hours ago,
	// must not drag the anchor back.
	anchor := onset(observations)
	for i := range events {
		events[i].Offset = events[i].Observation.Timestamp.Sub(anchor)
	}
	return events
}

// Anchor returns the onset time the timeline is anchored at.
func Anchor(events []model.TimelineEvent) (time.Time, bool) {
	for _, ev := range events {
		if ev.Offset == 0 {
			return ev.Observation.Timestamp, true
		}
	}
	if len(events) == 0 {
		return time.Time{}, false
	}
	return events[0].Observation.Timestamp, true
}

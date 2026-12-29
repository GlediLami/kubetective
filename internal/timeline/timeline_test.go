package timeline

import (
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

func mk(kind string, ts time.Time) model.Observation {
	return collect.NewObservation(kind, model.SourceRef{System: "test"}, ts, model.ResourceRef{Kind: "pod", Name: "p1"}, map[string]any{}, 1.0)
}

func TestBuildSortsDedupsAndAnchors(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	// Duplicate (same content → same ID) plus out-of-order input.
	dupe := mk("container.terminated", base.Add(6*time.Minute))
	dupe.Payload = map[string]any{"reason": "OOMKilled"}
	evs := Build([]model.Observation{
		mk("event.recorded", base.Add(7*time.Minute)),
		dupe,
		mk("container.terminated", base.Add(6*time.Minute)), // same content → dedup
		mk("container.terminated", base.Add(12*time.Minute)),
		mk("pod.state", base.Add(1*time.Minute)),
	})

	if len(evs) != 4 {
		t.Fatalf("len = %d, want 4 (one dupe removed)", len(evs))
	}
	for i := 1; i < len(evs); i++ {
		if evs[i].Observation.Timestamp.Before(evs[i-1].Observation.Timestamp) {
			t.Fatalf("timeline not sorted at %d", i)
		}
	}
	// The onset is the first failure. The pod started five minutes earlier, and
	// a start is not a failure.
	anchor, ok := Anchor(evs)
	if !ok {
		t.Fatal("no anchor")
	}
	if want := base.Add(6 * time.Minute); !anchor.Equal(want) {
		t.Fatalf("anchor = %v, want %v", anchor, want)
	}
	if evs[0].Offset != -5*time.Minute {
		t.Fatalf("first event offset = %v, want -5m", evs[0].Offset)
	}
	if evs[len(evs)-1].Offset != 6*time.Minute {
		t.Fatalf("last offset = %v, want 6m", evs[len(evs)-1].Offset)
	}
}

func TestBuildEmpty(t *testing.T) {
	if evs := Build(nil); len(evs) != 0 {
		t.Fatalf("empty input must produce empty timeline, got %d", len(evs))
	}
	if _, ok := Anchor(nil); ok {
		t.Fatal("empty timeline must have no anchor")
	}
}

// A non-critical observation hours before the incident must not drag the
// anchor back. Without a failure in the record, the pod's start is the anchor.
func TestBuildAnchorIgnoresOldNonCriticalEvents(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	evs := Build([]model.Observation{
		mk("node.condition", base.Add(-2*time.Hour)),
		mk("pod.state", base),
	})
	anchor, ok := Anchor(evs)
	if !ok {
		t.Fatal("no anchor")
	}
	if !anchor.Equal(base) {
		t.Fatalf("anchor = %v, want %v (old node condition must not shift it)", anchor, base)
	}
}

// Zero-timestamp observations are data-quality noise: they must be skipped,
// not anchored on.
func TestBuildSkipsZeroTimestamp(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	zero := mk("pod.state", time.Time{})
	evs := Build([]model.Observation{zero, mk("pod.state", base)})
	if len(evs) != 1 {
		t.Fatalf("events = %d, want 1 (zero-timestamp skipped)", len(evs))
	}
	anchor, ok := Anchor(evs)
	if !ok || !anchor.Equal(base) {
		t.Fatalf("anchor = %v, %v; want %v", anchor, ok, base)
	}
}

// The timeline and the analyzers must agree on what "before the onset" means: a
// commit between the pod's start and the first crash came before the failure.
func TestOnsetIsTheFirstFailure(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	done := mk("container.terminated", base.Add(time.Minute))
	done.Payload = map[string]any{"reason": "Completed"}
	warn := mk("event.recorded", base.Add(3*time.Minute))
	warn.Payload = map[string]any{"type": "Warning"}
	commit := mk("git.commit", base.Add(7*time.Minute))
	crash := mk("container.terminated", base.Add(13*time.Minute))

	for _, tc := range []struct {
		name string
		obs  []model.Observation
		want time.Duration
	}{
		{"first crash", []model.Observation{mk("pod.state", base), done, warn, commit, crash}, 13 * time.Minute},
		{"warning event without a crash", []model.Observation{mk("pod.state", base), done, warn, commit}, 3 * time.Minute},
		{"nothing failed", []model.Observation{mk("node.condition", base.Add(-time.Hour)), mk("pod.state", base), commit}, 0},
	} {
		anchor, _ := Anchor(Build(tc.obs))
		if got := anchor.Sub(base); got != tc.want {
			t.Errorf("%s: onset at %v, want %v", tc.name, got, tc.want)
		}
	}
}

package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
)

func incident(at time.Time, target string, cat model.HypothesisCategory, claim string) *model.Incident {
	return &model.Incident{
		ID:   fmt.Sprintf("incident-%d-x", at.Unix()),
		Meta: model.IncidentMeta{ClusterID: "c1", Target: target, RecordVersion: 1},
		Result: &model.IncidentResultRecord{Hypotheses: []model.Hypothesis{
			{ID: "a.b", Category: cat, Claim: claim, Score: &model.ScoreBreakdown{Score: 0.9}}}},
	}
}

func TestSeenBefore(t *testing.T) {
	now := time.Now()
	store := record.NewStore(t.TempDir())
	save := func(i *model.Incident) *model.Incident {
		if _, err := store.Save(i); err != nil {
			t.Fatal(err)
		}
		return i
	}
	day := 24 * time.Hour
	fixed := save(incident(now.Add(-50*day), "deployment/prod/shop", model.CatMemory, "old"))
	save(incident(now.Add(-10*day), "deployment/prod/shop", model.CatMemory, "newer, no fix noted"))
	save(incident(now.Add(-9*day), "deployment/prod/shop", model.CatImage, "other cause"))
	save(incident(now.Add(-8*day), "deployment/prod/cart", model.CatMemory, "other workload"))
	save(incident(now.Add(-7*day), "deployment/prod/cart", model.CatMemory, "claim"))
	other := incident(now.Add(-6*day), "deployment/prod/shop", model.CatMemory, "other cluster")
	other.Meta.ClusterID = "c2"
	save(other)
	save(incident(now.Add(-5*time.Minute), "deployment/prod/shop", model.CatMemory, "the same incident, just now"))
	if err := store.Resolve(fixed.ID, model.Resolution{Note: "rolled back 9f2c1a7", At: now}); err != nil {
		t.Fatal(err)
	}

	// A pod target is matched through its owners.
	cur := incident(now, "pod/prod/shop-abc-x1", model.CatMemory, "claim")
	ref := func(k, n string) model.ResourceRef { return model.ResourceRef{Kind: k, Namespace: "prod", Name: n} }
	cur.Observations = []model.Observation{
		{Kind: "resource.owner", Resource: ref("pod", "shop-abc-x1"), Payload: map[string]any{"owner_name": "shop-abc"}},
		{Kind: "resource.owner", Resource: ref("ReplicaSet", "shop-abc"), Payload: map[string]any{"owner_name": "shop"}},
	}
	save(cur)

	got := SeenBefore(store, cur, now)
	want := []string{"old", "newer, no fix noted", "claim"}
	if len(got) != len(want) {
		t.Fatalf("got %d past incidents: %+v", len(got), got)
	}
	for i := range want {
		if got[i].Cause != want[i] {
			t.Errorf("#%d = %q, want %q", i, got[i].Cause, want[i])
		}
	}
	if got[0].Resolution == nil || got[0].Resolution.Note != "rolled back 9f2c1a7" {
		t.Errorf("resolution = %+v", got[0].Resolution)
	}
	if got[2].SameWorkload {
		t.Error("cart is another workload")
	}
}

// applied writes what `kubetective action --apply` writes into a record.
func applied(t *testing.T, dir, id string, at time.Time) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintf(f, `{"kind":"action.audit","user":"ann","timestamp":%q,"result":"rolled back deployment/shop to revision 3"}`+"\n", at.Format(time.RFC3339))
}

func TestAnAppliedActionIsNoFixUntilItHelped(t *testing.T) {
	now := time.Now()
	const target = "deployment/prod/shop"
	healthy := func(at time.Time) *model.Incident {
		i := incident(at, target, "", "")
		i.Result.Hypotheses = nil
		i.Observations = []model.Observation{{ID: "p", Kind: "pod.state", Resource: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "shop-1"}, Payload: map[string]any{"phase": "Running", "age_seconds": 900}}}
		return i
	}
	unread := func(at time.Time) *model.Incident {
		i := healthy(at)
		i.Observations = nil
		return i
	}
	stuck := func(at time.Time) *model.Incident {
		i := healthy(at)
		i.Observations[0].Payload["phase"] = "Pending"
		return i
	}
	broken := func(at time.Time) *model.Incident { return incident(at, target, model.CatImage, "bad image") }
	for _, c := range []struct {
		name  string
		since time.Duration // the action, before now
		later []*model.Incident
		want  string // fixed | tried | nothing
	}{
		{"it is back after 10 minutes", 10 * time.Minute, nil, "tried"},
		{"it is back after a day, and nobody looked", 24 * time.Hour, nil, "tried"},
		{"the rollout still runs", 30 * time.Second, nil, "nothing"},
		{"healthy later, and back a day after", 24 * time.Hour, []*model.Incident{healthy(now.Add(-20 * time.Hour))}, "fixed"},
		{"healthy before the action", 24 * time.Hour, []*model.Incident{healthy(now.Add(-25 * time.Hour))}, "tried"},
		{"healthy for a moment, then undone", 24 * time.Hour, []*model.Incident{healthy(now.Add(-24*time.Hour + time.Minute)), broken(now.Add(-24*time.Hour + 5*time.Minute))}, "tried"},
		{"healthy for a moment, and broken now", 10 * time.Minute, []*model.Incident{healthy(now.Add(-9 * time.Minute))}, "tried"},
		{"nothing could be read later", 24 * time.Hour, []*model.Incident{unread(now.Add(-20 * time.Hour))}, "tried"},
		{"broken in another way later", 24 * time.Hour, []*model.Incident{stuck(now.Add(-20 * time.Hour))}, "tried"},
	} {
		dir := t.TempDir()
		store := record.NewStore(dir)
		past := broken(now.Add(-c.since - 5*time.Minute))
		past.ID += "-past"
		cur := broken(now)
		for _, i := range append(c.later, past, cur) {
			if _, err := store.Save(i); err != nil {
				t.Fatal(err)
			}
		}
		applied(t, dir, past.ID, now.Add(-c.since))
		got := "nothing"
		for _, p := range SeenBefore(store, cur, now) {
			if p.ID != past.ID {
				continue
			}
			if got = "none"; p.Resolution != nil {
				got = "fixed"
			} else if p.Tried != nil {
				got = "tried"
			}
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

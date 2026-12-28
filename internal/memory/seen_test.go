package memory

import (
	"fmt"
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

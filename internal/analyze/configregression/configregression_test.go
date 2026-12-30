package configregression

import (
	"context"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

func mk(kind string, res model.ResourceRef, ts time.Time, payload map[string]any) model.Observation {
	return collect.NewObservation(kind, model.SourceRef{System: "test"}, ts, res, payload, 1.0)
}

func TestConfigRegressionAnalyzerWithCommit(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-abc"}
	in := &analyze.AnalysisInput{Observations: []model.Observation{
		mk("pod.state", pod, base.Add(-15*time.Minute), map[string]any{"phase": "Running"}),
		mk("container.terminated", pod, base, map[string]any{"reason": "OOMKilled", "exit_code": int64(137), "restarts": int64(2)}),
		// The regression: a commit 6 minutes before the first OOM.
		mk("git.commit", pod, base.Add(-6*time.Minute), map[string]any{
			"sha": "abc12345", "author": "Engineer", "message": "bump CACHE_SIZE to 50000\n", "files": []string{"api.yaml"},
		}),
	}}

	a := New()
	findings, hypotheses, _, err := a.Analyze(context.Background(), in)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("findings = %d, want 1", len(findings))
	}
	if len(hypotheses) != 1 {
		t.Fatalf("hypotheses = %d, want 1", len(hypotheses))
	}
	h := hypotheses[0]
	if h.Category != model.CatConfig {
		t.Errorf("category = %s, want config-regression", h.Category)
	}
	// commit 30 + recency 25 = 55 → 0.88.
	if h.Score == nil || h.Score.Score < 0.8 {
		t.Errorf("score = %v, want ≥ 0.8", h.Score)
	}
	hasRecency := false
	for _, line := range h.Score.Lines {
		if line.EvidenceID == "configregression.api-abc.recency" {
			hasRecency = true
		}
	}
	if !hasRecency {
		t.Error("missing recency evidence (commit 6 min before onset)")
	}
	if findings[0].Description != "Configuration regression: commit abc12345 (bump CACHE_SIZE to 50000) preceded the failure" {
		t.Errorf("finding = %q", findings[0].Description)
	}
}

func TestConfigRegressionSilentWithoutSymptom(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-abc"}
	in := &analyze.AnalysisInput{Observations: []model.Observation{
		mk("pod.state", pod, base, map[string]any{"phase": "Running"}),
		mk("git.commit", pod, base.Add(-6*time.Minute), map[string]any{"sha": "abc12345", "message": "bump cache"}),
	}}
	findings, hypotheses, _, err := New().Analyze(context.Background(), in)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(findings) != 0 || len(hypotheses) != 0 {
		t.Fatalf("regression claim without a symptom must stay silent: %d findings, %d hypotheses", len(findings), len(hypotheses))
	}
}

// "The deployment exists and a pod is failing" is true of every investigation.
// Until 1.1 it scored 65 to 79% as a configuration regression with no commit.
func TestConfigRegressionNeedsACommitOrGitOpsTrouble(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-abc"}
	in := &analyze.AnalysisInput{Observations: []model.Observation{
		mk("pod.state", pod, base, map[string]any{"phase": "Running"}),
		mk("container.waiting", pod, base.Add(5*time.Minute), map[string]any{"reason": "CrashLoopBackOff"}),
		mk("deployment.state", model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}, base.Add(-10*time.Minute), map[string]any{}),
		mk("gitops.state", model.ResourceRef{Kind: "application", Namespace: "prod", Name: "api"}, base, map[string]any{"health": "Healthy", "sync": "Synced"}),
	}}
	findings, hypotheses, _, err := New().Analyze(context.Background(), in)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(findings) != 0 || len(hypotheses) != 0 {
		t.Fatalf("claimed a regression with nothing to point at: %v", hypotheses)
	}
}

func TestConfigRegressionGitOpsTrouble(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "checkout-abc"}
	app := model.ResourceRef{Kind: "application", Namespace: "prod", Name: "checkout-app"}
	in := &analyze.AnalysisInput{Observations: []model.Observation{
		mk("pod.state", pod, base, map[string]any{"phase": "Running"}),
		mk("container.waiting", pod, base.Add(3*time.Minute), map[string]any{"reason": "CrashLoopBackOff"}),
		mk("gitops.state", app, base.Add(-2*time.Minute), map[string]any{
			"controller": "argocd", "kind": "Application", "health": "Degraded", "sync": "OutOfSync", "revision": "abc123",
		}),
	}}
	_, hypotheses, _, err := New().Analyze(context.Background(), in)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(hypotheses) != 1 {
		t.Fatalf("hypotheses = %d, want 1", len(hypotheses))
	}
	h := hypotheses[0]
	hasGitOps := false
	for _, line := range h.Score.Lines {
		if line.EvidenceID == "configregression.checkout-app.gitops" {
			hasGitOps = true
		}
	}
	if !hasGitOps {
		t.Error("missing gitops evidence for a Degraded application")
	}
}

// Bad health is what a crash looks like from outside. Records from before 1.6.1
// hold no time of a sync, and there OutOfSync is what is left to go by.
func TestHealthAloneIsNoChange(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		payload map[string]any
		want    int
	}{
		{map[string]any{"health": "Degraded", "sync": "Synced"}, 0},
		{map[string]any{"health": "Missing", "sync": "OutOfSync"}, 1},
		{map[string]any{"condition": "Ready:False (health check failed after 30s: timeout waiting for: [Deployment/prod/api status: 'InProgress'])"}, 0},
		{map[string]any{"condition": "Ready:False (kustomize build failed)"}, 1},
	} {
		in := &analyze.AnalysisInput{Observations: []model.Observation{
			mk("container.waiting", model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-abc"}, base, map[string]any{"reason": "CrashLoopBackOff"}),
			mk("gitops.state", model.ResourceRef{Kind: "application", Namespace: "prod", Name: "api"}, base, c.payload),
		}}
		if _, hs, _, err := New().Analyze(context.Background(), in); err != nil || len(hs) != c.want {
			t.Errorf("%v: %d hypotheses, want %d (%v)", c.payload, len(hs), c.want, err)
		}
	}
}

// Every run of a CronJob makes a new pod. Only a run whose template differs from
// the run before shows that a deploy changed it.
func TestDeployBeforeAFailedCronJob(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	pod, job := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "report-1-x"}, model.ResourceRef{Kind: "job", Namespace: "prod", Name: "report-1"}
	const deployed = "Flux HelmRelease jobs deployed revision 1.2.0 6 minutes before the failure"
	for changedAfter, blamed := range map[string]bool{"": false, "2026-08-07T13:00:00Z": true, "2026-08-07T14:02:00Z": false} {
		state := map[string]any{"created": "2026-08-07T14:00:00Z"}
		if changedAfter != "" {
			state["changed_after"] = changedAfter
		}
		obs := []model.Observation{
			mk("pod.state", pod, base, map[string]any{"phase": "Failed"}),
			mk("container.terminated", pod, base.Add(time.Minute), map[string]any{"reason": "Error", "exit_code": 1}),
			mk("resource.owner", pod, base, map[string]any{"owner_kind": "Job", "owner_name": "report-1"}),
			mk("job.state", job, base, state),
			mk("gitops.state", model.ResourceRef{Kind: "helmrelease", Namespace: "prod", Name: "jobs"}, base.Add(-time.Hour), map[string]any{
				"controller": "flux", "kind": "HelmRelease", "match": "labels", "workloads": []any{"report"},
				"deploys": []any{map[string]any{"started": "2026-08-07T13:55:00Z", "finished": "2026-08-07T13:55:00Z", "revision": "1.2.0"}}}),
		}
		_, hs, _, err := New().Analyze(context.Background(), &analyze.AnalysisInput{Observations: obs})
		if err != nil {
			t.Fatal(err)
		}
		hints := New().Hints(obs)
		if blamed && (len(hs) != 1 || len(hints) != 0 || hs[0].Claim != changePreceded+". "+deployed) {
			t.Errorf("changed after %s: %+v, hints %+v", changedAfter, hs, hints)
		}
		if !blamed && (len(hs) != 0 || len(hints) != 1 || hints[0].Description != "a hint, not a proven cause: "+deployed+". Nothing shows that it changed report") {
			t.Errorf("changed after %q: %+v, hints %+v", changedAfter, hs, hints)
		}
	}
}

// The template of a Job cannot change, so a Job made by the deploy is the change.
func TestDeployThatMadeTheJob(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	pod, job := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "migrate-x"}, model.ResourceRef{Kind: "job", Namespace: "prod", Name: "migrate"}
	for created, blamed := range map[string]bool{"2026-08-07T13:55:10Z": true, "2026-08-07T09:00:00Z": false} {
		obs := []model.Observation{
			mk("pod.state", pod, base, map[string]any{"phase": "Failed"}),
			mk("container.terminated", pod, base.Add(time.Minute), map[string]any{"reason": "Error", "exit_code": 1}),
			mk("resource.owner", pod, base, map[string]any{"owner_kind": "Job", "owner_name": "migrate"}),
			mk("job.state", job, base, map[string]any{"created": created}),
			mk("gitops.state", model.ResourceRef{Kind: "application", Namespace: "prod", Name: "shop"}, base, map[string]any{
				"controller": "argocd", "match": "status.resources", "workloads": []any{"migrate"},
				"deploys": []any{map[string]any{"started": "2026-08-07T13:55:00Z", "finished": "2026-08-07T13:56:00Z", "revision": "9f2"}}}),
		}
		_, hs, _, err := New().Analyze(context.Background(), &analyze.AnalysisInput{Observations: obs})
		if err != nil {
			t.Fatal(err)
		}
		if hints := New().Hints(obs); (len(hs) == 1) != blamed || (len(hints) == 0) != blamed {
			t.Errorf("Job made at %s: %+v, hints %+v", created, hs, hints)
		}
	}
}

// Until 1.1 a commit made after the kill still scored 70 points as "preceded
// the failure".
func TestCommitAfterTheFailureIsNotTheCause(t *testing.T) {
	base := time.Date(2026, 8, 7, 14, 0, 0, 0, time.UTC)
	pod := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-abc"}
	dep := model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}
	crash := func(at time.Time) model.Observation {
		return mk("container.terminated", pod, at, map[string]any{"reason": "Error", "exit_code": 1})
	}
	run := func(obs ...model.Observation) []model.Hypothesis {
		obs = append(obs, mk("git.commit", dep, base, map[string]any{"sha": "abc", "message": "x"}),
			mk("deployment.state", dep, base, map[string]any{}))
		_, hs, _, err := New().Analyze(context.Background(), &analyze.AnalysisInput{Observations: obs})
		if err != nil {
			t.Fatal(err)
		}
		return hs
	}
	if hs := run(crash(base.Add(-10 * time.Minute))); len(hs) != 0 {
		t.Errorf("a commit after the only crash was blamed: %q", hs[0].Claim)
	}
	both := run(crash(base.Add(-10*time.Minute)), crash(base.Add(10*time.Minute)))
	after := run(crash(base.Add(10 * time.Minute)))
	if len(both) != 1 || len(after) != 1 || both[0].Score.Score > 0.75 || after[0].Score.Score < 0.9 {
		t.Errorf("crashes on both sides = %+v, crash after = %+v", both, after)
	}
	// A node clock a few seconds behind does not clear the commit.
	if hs := run(crash(base.Add(-20 * time.Second))); len(hs) != 1 {
		t.Error("clock skew cleared the commit")
	}
}

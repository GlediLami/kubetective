package action

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func scored(cat model.HypothesisCategory) model.Hypothesis {
	return model.Hypothesis{
		ID: "h", Claim: "claim for " + string(cat), Category: cat, Status: model.StatusLikely,
		Score:    &model.ScoreBreakdown{Score: 0.9},
		Evidence: []string{"e1"},
	}
}

func TestPlanRollbackOnRegression(t *testing.T) {
	res := &api.InvestigationResult{
		Incident:   &model.IncidentSummary{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}, Status: "OOMKILLED"},
		Hypotheses: []model.Hypothesis{scored(model.CatMemory)},
		Changes:    []model.Change{{Resource: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}, Relevance: 0.9}},
	}
	acts := Plan(res)
	if len(acts) != 1 || acts[0].Type != Rollback {
		t.Fatalf("actions = %+v, want 1 rollback", acts)
	}
	if acts[0].Target.Name != "checkout" {
		t.Errorf("target = %v", acts[0].Target)
	}
	if !strings.HasPrefix(acts[0].ID, "act-") || len(acts[0].ID) != 8+4 {
		t.Errorf("id = %q", acts[0].ID)
	}
	if !strings.Contains(acts[0].DryRun, "rollout undo") {
		t.Errorf("dry_run = %q", acts[0].DryRun)
	}
	// The printed hint must name the namespace the apply uses.
	if !strings.Contains(acts[0].DryRun, " -n prod ") {
		t.Errorf("dry_run = %q, want -n prod", acts[0].DryRun)
	}
}

func TestPlanNoChangeNoAction(t *testing.T) {
	res := &api.InvestigationResult{
		Incident:   &model.IncidentSummary{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}, Status: "OOMKILLED"},
		Hypotheses: []model.Hypothesis{scored(model.CatMemory)},
		// no changes → no rollback
	}
	if acts := Plan(res); len(acts) != 0 {
		t.Fatalf("actions = %+v, want none", acts)
	}
}

func TestPlanRestartPod(t *testing.T) {
	res := &api.InvestigationResult{
		Incident:   &model.IncidentSummary{Target: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "checkout-abc"}, Status: "CRASHLOOPBACKOFF"},
		Hypotheses: []model.Hypothesis{scored(model.CatCrashLoop)},
	}
	acts := Plan(res)
	if len(acts) != 1 || acts[0].Type != RestartPod {
		t.Fatalf("actions = %+v, want 1 restart-pod", acts)
	}
	if !strings.Contains(acts[0].DryRun, "delete pod") {
		t.Errorf("dry_run = %q", acts[0].DryRun)
	}
}

func TestPlanRuledOutIsNotActionable(t *testing.T) {
	h := scored(model.CatMemory)
	h.Status = model.StatusRuledOut
	res := &api.InvestigationResult{
		Incident:   &model.IncidentSummary{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}, Status: "OOMKILLED"},
		Hypotheses: []model.Hypothesis{h},
		Changes:    []model.Change{{Resource: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}, Relevance: 0.9}},
	}
	if acts := Plan(res); len(acts) != 0 {
		t.Fatalf("actions = %+v, want none for ruled-out hypothesis", acts)
	}
}

// --- appliers ---

func rs(ns, name, owner string, rev int, image string) *appsv1.ReplicaSet {
	return &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns,
			Annotations:     map[string]string{revisionAnnotation: strconv.Itoa(rev)},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: owner, APIVersion: "apps/v1", Controller: boolPtr(true)}},
		},
		Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: image}}}}},
	}
}

func TestApplyRollback(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "prod"},
		Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"marker": "x"}}, // must be REPLACED by rollback
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "app:v42"}}},
			}},
	}
	kc := fake.NewSimpleClientset(dep,
		rs("prod", "checkout-7f84c9", "checkout", 2, "app:v42"),
		rs("prod", "checkout-6b4bf88", "checkout", 1, "app:v41"),
	)
	a := NewApplier(kc)
	out, err := a.Apply(context.Background(), Action{Type: Rollback, Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}})
	if err != nil {
		t.Fatalf("Apply rollback: %v", err)
	}
	if !strings.Contains(out, "revision 1") {
		t.Errorf("result = %q, want rollback to revision 1", out)
	}
	got, _ := kc.AppsV1().Deployments("prod").Get(context.Background(), "checkout", metav1.GetOptions{})
	if got.Spec.Template.Spec.Containers[0].Image != "app:v41" {
		t.Errorf("template image = %q, want app:v41 (previous revision)", got.Spec.Template.Spec.Containers[0].Image)
	}
	// Regression: the rollback must REPLACE the template wholesale, not merge
	// it - a stale annotation from the current revision must not survive.
	if _, has := got.Spec.Template.Annotations["marker"]; has {
		t.Errorf("template annotations = %v: stale 'marker' survived the rollback", got.Spec.Template.Annotations)
	}
}

func TestApplyRollbackNoPreviousRevision(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{}},
	}
	kc := fake.NewSimpleClientset(dep, rs("prod", "checkout-7f84c9", "checkout", 1, "app:v42"))
	a := NewApplier(kc)
	_, err := a.Apply(context.Background(), Action{Type: Rollback, Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}})
	if err == nil || !strings.Contains(err.Error(), "no previous revision") {
		t.Fatalf("error = %v, want no-previous-revision error", err)
	}
}

func TestApplyRestartPod(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "checkout-abc", Namespace: "prod"}}
	kc := fake.NewSimpleClientset(pod)
	a := NewApplier(kc)
	out, err := a.Apply(context.Background(), Action{Type: RestartPod, Target: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "checkout-abc"}})
	if err != nil {
		t.Fatalf("Apply restart: %v", err)
	}
	if !strings.Contains(out, "deleted pod/checkout-abc") {
		t.Errorf("result = %q", out)
	}
	if _, err := kc.CoreV1().Pods("prod").Get(context.Background(), "checkout-abc", metav1.GetOptions{}); err == nil {
		t.Error("pod still exists after delete")
	}
}

func TestFileAuditSinkAppends(t *testing.T) {
	dir := t.TempDir()
	sink := FileAuditSink{Dir: dir}
	rec := AuditRecord{Kind: "action.audit", User: "alice", IncidentID: "inc-1", Action: "rollback", Resource: "deployment/prod/checkout", Approval: "explicit", Result: "ok"}
	if err := sink.AppendAudit("inc-1", rec); err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "inc-1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["user"] != "alice" || got["approval"] != "explicit" {
		t.Errorf("audit line = %s", raw)
	}
}

// small helpers
func boolPtr(b bool) *bool { return &b }

// revs renders the earlier revisions as the collector records them.
func revs(list ...map[string]any) []model.Observation {
	return []model.Observation{
		{ID: "d", Kind: "deployment.state", Resource: checkout, Payload: map[string]any{"revisions": list}},
		{ID: "w", Kind: "container.waiting", Resource: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "checkout-1"}, Payload: map[string]any{"container": "c", "reason": "ImagePullBackOff"}},
	}
}

var checkout = model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}

func rev(n, ready int, failing string, fields ...string) map[string]any {
	var diff []map[string]any
	for _, f := range fields {
		diff = append(diff, map[string]any{"container": "c", "field": f})
	}
	return map[string]any{"revision": n, "ready_pods": ready, "failing": failing, "changes": diff}
}

func TestPlanPicksARevisionThatWorks(t *testing.T) {
	for _, c := range []struct {
		name    string
		cat     model.HypothesisCategory
		obs     []model.Observation
		want    string // revision, or "" for no rollback
		risk    model.Risk
		unknown bool
	}{
		{"the previous one works", model.CatImage, revs(rev(3, 2, "", "image")), "3", model.RiskLow, false},
		{"an older one works", model.CatImage, revs(rev(4, 0, "", "image"), rev(3, 1, "", "image")), "3", model.RiskLow, false},
		{"the previous one fails too", model.CatImage, revs(rev(4, 0, "ErrImagePull", "image"), rev(3, 1, "", "image")), "3", model.RiskLow, false},
		{"nothing is known", model.CatCrashLoop, revs(rev(3, 0, "", "env")), "3", model.RiskMedium, true},
		{"nothing is known, memory", model.CatMemory, revs(rev(3, 0, "", "memory limit")), "3", model.RiskHigh, true},
		{"the same image", model.CatImage, revs(rev(3, 0, "", "env")), "", "", false},
		{"no difference", model.CatCrashLoop, revs(rev(3, 1, "")), "", "", false},
		{"all fail", model.CatImage, revs(rev(3, 0, "ImagePullBackOff", "image")), "", "", false},
		{"the first version", model.CatCrashLoop, revs(), "", "", false},
		{"an old record", model.CatCrashLoop, nil, "previous", model.RiskMedium, true},
		{"an old record of an image", model.CatImage, nil, "", "", false},
		{"an old record of a changed image", model.CatImage, []model.Observation{{Kind: "rollout.changed", Resource: checkout, Payload: map[string]any{"changes": []map[string]any{{"container": "c", "field": "image"}}}}}, "previous", model.RiskMedium, true},
		{"an old record, and the version before failed", model.CatCrashLoop, []model.Observation{{Kind: "rollout.changed", Resource: checkout, Payload: map[string]any{"previous_failing": "CrashLoopBackOff"}}}, "", "", false},
	} {
		acts := Plan(&api.InvestigationResult{
			Incident: &model.IncidentSummary{Target: checkout}, Hypotheses: []model.Hypothesis{scored(c.cat)},
			Changes: []model.Change{{Resource: checkout}}, Observations: c.obs,
		})
		if c.want == "" {
			if len(acts) > 0 {
				t.Errorf("%s: offers %+v", c.name, acts)
			}
			continue
		}
		if len(acts) != 1 || acts[0].Args["revision"] != c.want || acts[0].Risk != c.risk || strings.Contains(acts[0].Warning, "not known to work") != c.unknown {
			t.Errorf("%s: %+v", c.name, acts)
			continue
		}
		if c.want != "previous" && !strings.Contains(acts[0].DryRun, "--to-revision="+c.want) {
			t.Errorf("%s: dry run %q", c.name, acts[0].DryRun)
		}
	}
}

// With a whole namespace as the target, only the broken deployment is changed.
func TestPlanChangesNoOtherDeployment(t *testing.T) {
	other := model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "cart"}
	h := scored(model.CatCrashLoop)
	h.Evidence = []string{"e1"}
	acts := Plan(&api.InvestigationResult{
		Incident: &model.IncidentSummary{Target: model.ResourceRef{Kind: "namespace", Name: "prod"}}, Hypotheses: []model.Hypothesis{h},
		Evidence:     []model.Evidence{{ID: "e1", Facts: []string{"d"}}},
		Changes:      []model.Change{{Resource: other}, {Resource: checkout}},
		Observations: append(revs(rev(3, 1, "", "env")), model.Observation{ID: "o", Kind: "deployment.state", Resource: other, Payload: map[string]any{"revisions": []map[string]any{rev(7, 1, "", "env")}}}),
	})
	if len(acts) != 1 || acts[0].Target != checkout {
		t.Errorf("%+v", acts)
	}
}

func TestApplyRollbackToTheNamedRevision(t *testing.T) {
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "prod"}}
	good := rs("prod", "checkout-good", "checkout", 1, "app:v1")
	good.Spec.Template.Labels = map[string]string{"app": "checkout", "pod-template-hash": "good"}
	kc := fake.NewSimpleClientset(dep, good, rs("prod", "checkout-bad", "checkout", 2, "app:nope"), rs("prod", "checkout-now", "checkout", 3, "app:v3"))
	apply := func(n string) (string, error) {
		return NewApplier(kc).Apply(context.Background(), Action{Type: Rollback, Target: checkout, Args: map[string]string{"revision": n}})
	}
	for _, n := range []string{"3", "9"} { // the current one, and one that is gone
		if _, err := apply(n); err == nil {
			t.Errorf("revision %s was accepted", n)
		}
	}
	out, err := apply("1")
	if err != nil || !strings.Contains(out, "to revision 1 requested") || strings.Contains(out, "rolled back") {
		t.Errorf("%q, %v", out, err)
	}
	got, _ := kc.AppsV1().Deployments("prod").Get(context.Background(), "checkout", metav1.GetOptions{})
	if got.Spec.Template.Spec.Containers[0].Image != "app:v1" {
		t.Errorf("image = %s", got.Spec.Template.Spec.Containers[0].Image)
	}
	// The hash belongs to the ReplicaSet, not to the deployment.
	if got.Spec.Template.Labels["pod-template-hash"] != "" || got.Spec.Template.Labels["app"] != "checkout" {
		t.Errorf("labels = %v", got.Spec.Template.Labels)
	}
}

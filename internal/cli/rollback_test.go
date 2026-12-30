package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/action"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// withEarlier is a cluster with the workload and earlier revisions of it, the
// newest first. Each number says how many ready pods that revision has.
func withEarlier(t *testing.T, w workload, ready ...int32) *fake.Clientset {
	t.Helper()
	c, ctx := cluster(nil, w), context.Background()
	sets := c.AppsV1().ReplicaSets("prod")
	cur, err := sets.Get(ctx, w.name+"-abc12", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	number := func(n int) map[string]string {
		return map[string]string{"deployment.kubernetes.io/revision": string(rune('0' + n))}
	}
	yes := true
	cur.OwnerReferences[0].Controller = &yes
	cur.Annotations, cur.Spec.Template.Spec = number(len(ready)+1), w.spec
	if _, err := sets.Update(ctx, cur, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	for i, n := range ready {
		number, name := number(len(ready)-i), w.name+"-old"+string(rune('0'+len(ready)-i))
		spec := *w.spec.DeepCopy()
		spec.Containers[0].Image = "app:earlier"
		old := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", UID: types.UID(name), Annotations: number, OwnerReferences: cur.OwnerReferences,
			CreationTimestamp: ago(200 * time.Minute)}, Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: spec}},
			Status: appsv1.ReplicaSetStatus{Replicas: n, ReadyReplicas: n}}
		if _, err := sets.Create(ctx, old, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestRollbackGoesToARevisionThatWorks(t *testing.T) {
	plan := func(w workload, ready ...int32) (*api.InvestigationResult, []action.Action) {
		res := diagnose(t, withEarlier(t, w, ready...), "deployment", w.name)
		return res, action.Plan(res)
	}
	// A bad image without GitOps. The old pod still serves.
	res, acts := plan(brokenImage("shop"), 0, 1)
	if len(acts) != 1 || acts[0].Args["revision"] != "1" || acts[0].Warning != "" || acts[0].Risk != model.RiskLow || !strings.Contains(acts[0].Reason, "Revision 1 has 1 ready pod(s) now") {
		t.Errorf("%+v, %v", acts, res.Incident)
	}
	if _, acts = plan(brokenImage("shop"), 0); len(acts) != 1 || acts[0].Risk != model.RiskMedium || !strings.Contains(acts[0].Warning, "revision 1 is not known to work") {
		t.Errorf("%+v", acts)
	}
	// The first version of a workload has nothing to go back to.
	res = diagnose(t, cluster(nil, brokenImage("shop")), "deployment", "shop")
	if acts = action.Plan(res); len(acts) > 0 || action.NoRollback(res) != "deployment/shop has no earlier revision to go back to" {
		t.Errorf("%+v, %q", acts, action.NoRollback(res))
	}
}

func TestAppliedDoesNotClaimSuccess(t *testing.T) {
	c := withEarlier(t, brokenImage("shop"), 1)
	act := action.Plan(diagnose(t, c, "deployment", "shop"))[0]
	result, err := action.NewApplier(c).Apply(context.Background(), act)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	renderApplied(&out, act, result)
	if s := out.String(); !strings.Contains(s, "requested") || !strings.Contains(s, "Check it: kubectl rollout status deployment/shop -n prod") || strings.Contains(s, "✓") || strings.Contains(s, "rolled back") {
		t.Error(s)
	}
}

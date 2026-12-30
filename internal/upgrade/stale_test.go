package upgrade

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

func readySince(d time.Duration) func(*corev1.Pod) {
	return func(p *corev1.Pod) { p.Status.Conditions[0].LastTransitionTime = ago(d) }
}

func named(name string, b *policyv1.PodDisruptionBudget) *policyv1.PodDisruptionBudget {
	b.Name = name
	return b
}

// Kubernetes updates only one of two budgets for a pod, so the numbers of the other are old.
func TestTwoBudgetsAreOneFinding(t *testing.T) {
	r := run(t, Options{Node: "node-a"}, node("node-a"), node("node-b"), pod("web", "aaaaa", "node-a", readySince(time.Hour)), pod("web", "bbbbb", "node-b", readySince(time.Hour)),
		named("twice-a", budget("web", 1, 2, 2, 1)), named("twice-b", budget("web", 1, 0, 2, 0)))
	if len(r.Findings) == 0 || r.Findings[0].Kind != "budget-twice" || strings.Contains(text(r), "healthy") || find(r, "budget-broken") != nil || find(r, "budget-not-counted") != nil {
		t.Errorf("%s", text(r))
	}
}

// The pods themselves decide whether they are healthy.
func TestBudgetWithNumbersThatAreOld(t *testing.T) {
	web := func(id, on string, change ...func(*corev1.Pod)) *corev1.Pod { return pod("web", id, on, change...) }
	both := func(p *corev1.Pod) { p.Labels["also"] = "yes" }
	also := named("also", budget("web", 0, 1, 1, 1))
	also.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"also": "yes"}}
	leaving := budget("web", 1, 1, 2, 0)
	leaving.Status.DisruptedPods = map[string]metav1.Time{"web-6d4cf56db6-bbbbb": ago(10 * time.Second)}
	for name, c := range map[string]struct {
		objs             []runtime.Object
		kind, text, next string
		side             model.Side
	}{
		"both are ready for an hour": {[]runtime.Object{web("aaaaa", "node-a", readySince(time.Hour)), web("bbbbb", "node-b", readySince(time.Hour)), budget("web", 1, 0, 2, 0)},
			"budget-not-counted", "although 2 of 2 pods are ready", "kube-controller-manager", model.SidePlatform},
		"one got ready just now": {[]runtime.Object{web("aaaaa", "node-a", readySince(time.Hour)), web("bbbbb", "node-b", readySince(10*time.Second)), budget("web", 1, 1, 2, 0)},
			"budget-not-counted", "2 of 2 pods are ready", "wait a minute", model.SideUnclear},
		"another budget takes some of them": {[]runtime.Object{web("aaaaa", "node-a", readySince(time.Hour)), web("bbbbb", "node-b", readySince(time.Hour), both), budget("web", 1, 0, 2, 0), also},
			"budget-not-counted", "another budget selects some of them too", "keep one budget for each pod", model.SideWorkload},
		"one is really not ready": {[]runtime.Object{web("aaaaa", "node-a", readySince(time.Hour)), web("bbbbb", "node-b", isNotReady), budget("web", 1, 0, 2, 0)},
			"budget-broken", "only 1 of 2 pods are healthy", "repair the pods", model.SideUnclear},
		"an eviction goes on": {[]runtime.Object{web("aaaaa", "node-a", readySince(time.Hour)), web("bbbbb", "node-b", readySince(time.Hour)), leaving},
			"budget-broken", "only 1 of 2 pods are healthy", "", model.SideUnclear},
	} {
		r := run(t, Options{Node: "node-a"}, append(c.objs, node("node-a"), node("node-b"))...)
		inTheGuide(t, guide(t), r)
		f := find(r, c.kind)
		if f == nil || f.Level != Blocks || !strings.Contains(f.Text, c.text) || !strings.Contains(f.Next, c.next) || f.Who.Side != c.side {
			t.Errorf("%s: %s", name, text(r))
		}
		if f != nil && c.kind != "budget-broken" && find(r, "budget-broken") != nil {
			t.Errorf("%s: %s", name, text(r))
		}
	}
}

// Seconds are normal. After minutes nobody counts, and no change to the workload helps.
func TestBudgetThatNobodyCounts(t *testing.T) {
	for age, want := range map[time.Duration]struct {
		next string
		side model.Side
	}{
		20 * time.Second: {"wait a minute", model.SideUnclear},
		10 * time.Minute: {"kube-controller-manager", model.SidePlatform},
	} {
		b := budget("web", 1, 2, 2, 1)
		b.Generation, b.CreationTimestamp = 1, ago(age)
		f := find(run(t, Options{Node: "node-a"}, node("node-a"), node("node-b"), pod("web", "aaaaa", "node-a"), pod("web", "bbbbb", "node-b"), b), "budget-not-counted")
		if f == nil || !strings.Contains(f.Next, want.next) || f.Who.Side != want.side {
			t.Errorf("%s: %+v", age, f)
		}
	}
}

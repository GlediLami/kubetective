package scan

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func cordonedNode(name string) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.NodeSpec{Unschedulable: true}}
}

// podOf is a healthy pod of an app on node n1.
func podOf(app, name string) *corev1.Pod {
	return pod(name, of(app), func(p *corev1.Pod) { p.Spec.NodeName, p.Labels["app"] = "n1", app })
}

// budgetFor selects the pods of an app and needs all of them.
func budgetFor(name, app string, change ...func(*policyv1.PodDisruptionBudget)) *policyv1.PodDisruptionBudget {
	b := &policyv1.PodDisruptionBudget{ObjectMeta: meta(name, time.Hour),
		Spec:   policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}}},
		Status: policyv1.PodDisruptionBudgetStatus{ExpectedPods: 1, CurrentHealthy: 1, DesiredHealthy: 1}}
	for _, c := range change {
		c(b)
	}
	return b
}

func scanClient(t *testing.T, c *fake.Clientset) *Result {
	t.Helper()
	res, err := Run(context.Background(), c, &verdicts{}, Options{Now: now, Since: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Without the pods nobody knows whether a budget holds one on a cordoned node.
func TestDrainWithoutThePods(t *testing.T) {
	const gap = "not checked, because they could not be read: pods in prod"
	for name, c := range map[string]struct {
		objs   []runtime.Object
		refuse bool
		gap    bool
	}{
		"refused":              {[]runtime.Object{cordonedNode("n1"), podOf("db", "db-1"), budgetFor("db", "db")}, true, true},
		"read":                 {[]runtime.Object{cordonedNode("n1"), podOf("db", "db-1"), budgetFor("db", "db")}, false, false},
		"no node is cordoned":  {[]runtime.Object{podOf("db", "db-1"), budgetFor("db", "db")}, true, false},
		"there is no budget":   {[]runtime.Object{cordonedNode("n1"), podOf("db", "db-1")}, true, false},
		"the budget has space": {[]runtime.Object{cordonedNode("n1"), podOf("db", "db-1"), budgetFor("db", "db", withRoom)}, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			client := fake.NewClientset(c.objs...)
			if c.refuse {
				client.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
					return a.GetNamespace() == "prod", nil, forbidden("pods") // the scan itself asks for all namespaces
				})
			}
			res := scanClient(t, client)
			if s := textOf(res); strings.Contains(s, gap) != c.gap {
				t.Errorf("gap wanted: %v\n%s", c.gap, s)
			}
			if blocked := strings.Contains(summary(res), "blocks the drain"); blocked != (name == "read") {
				t.Errorf("items = %s", summary(res))
			}
		})
	}
}

func withRoom(b *policyv1.PodDisruptionBudget) {
	b.Status = policyv1.PodDisruptionBudgetStatus{ExpectedPods: 2, CurrentHealthy: 2, DesiredHealthy: 1, DisruptionsAllowed: 1}
}

// A namespace can have more pods than one answer of the API server.
func TestDrainReadsAllPods(t *testing.T) {
	client := fake.NewClientset(cordonedNode("n1"), podOf("db", "db-1"), budgetFor("db", "db"))
	client.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() != "prod" || a.(k8stesting.ListActionImpl).ListOptions.Continue != "" {
			return false, nil, nil
		}
		return true, &corev1.PodList{ListMeta: metav1.ListMeta{Continue: "more"}, Items: []corev1.Pod{*podOf("web", "web-1")}}, nil
	})
	if got := summary(scanClient(t, client)); got != "deployment/prod/db 0/0 blocks the drain of node n1" {
		t.Errorf("items = %s", got)
	}
}

// The eviction API refuses a pod with two budgets, even when both have room.
func TestDrainWithTwoBudgets(t *testing.T) {
	db, node := podOf("db", "db-1"), cordonedNode("n1")
	const blocked = "deployment/prod/db 0/0 blocks the drain of node n1"
	elsewhere := budgetFor("old", "db", withRoom)
	elsewhere.Namespace = "dev"
	for name, c := range map[string]struct {
		objs []runtime.Object
		want string
	}{
		"both have room":           {[]runtime.Object{node, db, podOf("db", "db-2"), budgetFor("db", "db", withRoom), budgetFor("old", "db", withRoom)}, blocked},
		"one is full":              {[]runtime.Object{node, db, budgetFor("db", "db"), budgetFor("old", "db", withRoom)}, blocked},
		"for different pods":       {[]runtime.Object{node, db, podOf("web", "web-1"), budgetFor("db", "db", withRoom), budgetFor("web", "web", withRoom)}, ""},
		"in another namespace":     {[]runtime.Object{node, db, budgetFor("db", "db", withRoom), elsewhere}, ""},
		"the node is not cordoned": {[]runtime.Object{&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}, db, budgetFor("db", "db", withRoom), budgetFor("old", "db", withRoom)}, ""},
		"a DaemonSet, which stays": {[]runtime.Object{node, pod("a-1", owner("DaemonSet", "a"), func(p *corev1.Pod) { p.Spec.NodeName, p.Labels = "n1", map[string]string{"app": "db"} }), budgetFor("db", "db", withRoom), budgetFor("old", "db", withRoom)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := summary(scanObjects(t, Options{}, c.objs...)); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

// Until Kubernetes has counted the pods again, the status is the one of the old rule.
func TestDrainWithABudgetThatJustChanged(t *testing.T) {
	changed := func(age time.Duration, observed int64) *policyv1.PodDisruptionBudget {
		at := ago(age)
		return budgetFor("db", "db", withRoom, func(b *policyv1.PodDisruptionBudget) {
			b.Generation, b.Status.ObservedGeneration = 2, observed
			b.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubectl", Time: &at, FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:minAvailable":{}}}`)}}
		})
	}
	made := changed(time.Hour, 0)
	made.ManagedFields, made.CreationTimestamp, made.Generation = nil, ago(20*time.Second), 1
	full := changed(20*time.Second, 2)
	full.Status = budgetFor("db", "db").Status
	full.Status.ObservedGeneration = 2
	const blocked = "deployment/prod/db 0/0 blocks the drain of node n1"
	const early = "PodDisruptionBudget db was made or changed less than a minute ago, too early to say. Kubernetes has not counted the pods of this budget yet, so nobody knows whether it holds up the drain of node n1"
	for name, c := range map[string]struct {
		budget *policyv1.PodDisruptionBudget
		node   *corev1.Node
		want   string
		early  string
	}{
		"changed just now":           {changed(20*time.Second, 1), cordonedNode("n1"), "", early},
		"made just now":              {made, cordonedNode("n1"), "", early},
		"never counted":              {changed(10*time.Minute, 1), cordonedNode("n1"), blocked, ""},
		"counted, and it is full":    {full, cordonedNode("n1"), blocked, ""},
		"counted, and it has room":   {changed(20*time.Second, 2), cordonedNode("n1"), "", ""},
		"the node takes pods as yet": {changed(20*time.Second, 1), &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			res := scanObjects(t, Options{}, c.node, podOf("db", "db-1"), c.budget)
			if got := summary(res); got != c.want {
				t.Errorf("items = %q, want %q", got, c.want)
			}
			var young string
			for _, it := range res.TooEarly {
				young += it.Cause
			}
			if young != c.early {
				t.Errorf("too early = %q, want %q", young, c.early)
			}
			if c.early != "" && strings.Contains(textOf(res), "nothing is broken") {
				t.Error(textOf(res))
			}
		})
	}
}

// The status of a budget can be older than its pods.
func TestDrainWithAPodThatJustGotReady(t *testing.T) {
	ready := func(name string, d time.Duration) *corev1.Pod {
		p := podOf("db", name)
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: ago(d)}}
		return p
	}
	old := budgetFor("db", "db", func(b *policyv1.PodDisruptionBudget) { b.Status.ExpectedPods, b.Status.CurrentHealthy = 2, 1 })
	for age, want := range map[time.Duration]string{10 * time.Second: "", 10 * time.Minute: "deployment/prod/db 0/0 blocks the drain of node n1"} {
		res := scanObjects(t, Options{}, cordonedNode("n1"), ready("db-1", time.Hour), ready("db-2", age), old)
		if got := summary(res); got != want {
			t.Errorf("%s: got %q, want %q", age, got, want)
		}
		if early := want == ""; early != (len(res.TooEarly) == 1 && strings.HasPrefix(res.TooEarly[0].Cause, "A pod of PodDisruptionBudget db became ready less than a minute ago")) {
			t.Errorf("%s: %+v", age, res.TooEarly)
		}
	}
}

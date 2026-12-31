package upgrade

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	ktesting "k8s.io/client-go/testing"
)

// What an upgrade check must not leave out. "Nothing blocks" is the worst wrong answer.

func maxUnavailable(app, n string, s policyv1.PodDisruptionBudgetStatus) *policyv1.PodDisruptionBudget {
	b := budget(app, 0, 0, 0, 0)
	v := intstr.Parse(n)
	b.Spec.MinAvailable, b.Spec.MaxUnavailable, b.Status = nil, &v, s
	return b
}

func notReady(p *corev1.Pod) { p.Status.Conditions[0].Status = corev1.ConditionFalse }
func bare(p *corev1.Pod)     { p.OwnerReferences = nil }

func guide(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../docs/guide.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func text(r *Result) string {
	var b bytes.Buffer
	r.Text(&b)
	return b.String()
}

func TestBudgetsThatHoldForAnotherReason(t *testing.T) {
	a, b := node("node-a"), node("node-b")
	old := budget("web", 1, 2, 3, 1)
	old.Name = "old"
	changed := budget("web", 1, 2, 2, 1)
	changed.Generation, changed.Status.ObservedGeneration = 2, 1
	percent := maxUnavailable("web", "1", policyv1.PodDisruptionBudgetStatus{CurrentHealthy: 1})
	half := intstr.FromString("50%")
	percent.Spec.MaxUnavailable, percent.Spec.MinAvailable = nil, &half
	failed := maxUnavailable("web", "1", policyv1.PodDisruptionBudgetStatus{Conditions: []metav1.Condition{
		{Type: policyv1.DisruptionAllowedCondition, Status: metav1.ConditionFalse, Reason: policyv1.SyncFailedReason, Message: `found no controllers for pod "web"`}}})
	for name, tc := range map[string]struct {
		objs []runtime.Object
		kind string
		text string
	}{
		// eviction.go: a pod that is not ready goes only when DesiredHealthy > 0.
		"one replica that is not ready, maxUnavailable 1": {[]runtime.Object{pod("web", "aaaaa", "node-a", notReady), maxUnavailable("web", "1", policyv1.PodDisruptionBudgetStatus{ExpectedPods: 1})}, "budget-broken", "0 of 1 pods are healthy. It keeps pods that are not ready too"},
		// disruption.go: pods without a controller count as 0 expected pods.
		"bare pods, maxUnavailable":        {[]runtime.Object{pod("web", "aaaaa", "node-a", bare), maxUnavailable("web", "1", policyv1.PodDisruptionBudgetStatus{CurrentHealthy: 1})}, "budget-cannot-count", "with maxUnavailable 1 Kubernetes counts the replicas of a controller"},
		"bare pods, minAvailable 50%":      {[]runtime.Object{pod("web", "aaaaa", "node-a", bare), percent}, "budget-cannot-count", "with minAvailable 50% Kubernetes counts"},
		"a budget that was just changed":   {[]runtime.Object{pod("web", "aaaaa", "node-a"), pod("web", "bbbbb", "node-b"), changed}, "budget-not-counted", "has not counted its pods"},
		"a budget that cannot count":       {[]runtime.Object{pod("web", "aaaaa", "node-a"), failed}, "budget-cannot-count", `found no controllers for pod "web"`},
		"two budgets, a pod not ready":     {[]runtime.Object{pod("web", "aaaaa", "node-a", notReady), budget("web", 1, 2, 3, 1), old}, "budget-twice", "(old, web)"},
		"a pod in a phase that is unknown": {[]runtime.Object{pod("web", "aaaaa", "node-a", func(p *corev1.Pod) { p.Status.Phase = corev1.PodUnknown }), budget("web", 1, 1, 1, 0)}, "budget-never", ""},
	} {
		res := run(t, Options{Node: "node-a"}, append(tc.objs, a, b)...)
		inTheGuide(t, guide(t), res)
		if f := find(res, tc.kind); f == nil || f.Level != Blocks || !strings.Contains(f.Text, tc.text) {
			t.Errorf("%s: %s", name, text(res))
		}
	}
}

func TestAdviceForABudgetThatNeedsAll(t *testing.T) {
	for _, tc := range []struct {
		min, max     string
		pods         int32
		has, without string
	}{
		{"", "0", 2, "maxUnavailable 1. More replicas do not help", "one more replica"},
		{"", "0%", 2, "More replicas do not help", "one more replica"},
		{"100%", "", 2, "More replicas do not help", "one more replica"},
		{"90%", "", 3, "at least 10 replicas", "one more replica"},
		{"99%", "", 3, "at least 100 replicas", "one more replica"},
		{"2", "", 2, "run one more replica", "do not help"},
	} {
		b := maxUnavailable("web", tc.max, policyv1.PodDisruptionBudgetStatus{DesiredHealthy: tc.pods, CurrentHealthy: tc.pods, ExpectedPods: tc.pods})
		if tc.min != "" {
			v := intstr.Parse(tc.min)
			b.Spec.MaxUnavailable, b.Spec.MinAvailable = nil, &v
		}
		f := find(run(t, Options{}, node("node-a"), node("node-b"), pod("web", "aaaaa", "node-a"), pod("web", "bbbbb", "node-b"), b), "budget-never")
		if f == nil || !strings.Contains(f.Next, tc.has) || strings.Contains(f.Next, tc.without) {
			t.Errorf("%+v: %+v", tc, f)
		}
	}
}

// The first pod of a workload must not decide the level for all of them.
func TestTheWorstPodDecides(t *testing.T) {
	high := int32(1000)
	big := func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Requests, p.Spec.Priority = list("3", "1Gi"), &high
	}
	ssd := func(n *corev1.Node) { n.Labels["disk"] = "ssd" }
	drained := func(n *corev1.Node) { n.Labels["drain"] = "yes" }
	// From node-a the pod can push "low" off node-c. Its sister on node-b is bound to a
	// volume in the zone of node-b, and can go nowhere.
	res := run(t, Options{Selector: "drain=yes"}, node("node-a", ssd, drained), node("node-b", ssd, drained, func(n *corev1.Node) { n.Labels["zone"] = "2" }), node("node-c", ssd),
		pod("big", "aaaaa", "node-a", big, func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"disk": "ssd"} }),
		pod("big", "bbbbb", "node-b", big, withVolume(claim("big-b"), false)),
		volume("big-b", "zone", "2", corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "disk"}}),
		pod("low", "ccccc", "node-c", func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests = list("2", "1Gi") }))
	f := find(res, "no-other-node")
	if f == nil || f.Level != Hurts || !strings.Contains(f.Text, "bbbbb") || !strings.Contains(f.Check, "bbbbb") || len(f.Pods) != 2 || len(f.Nodes) != 2 || !res.Reaches(Hurts) {
		t.Errorf("got %+v", f)
	}
}

func TestEveryVolumeAndPathIsNamed(t *testing.T) {
	disk := corev1.PersistentVolumeSource{Local: &corev1.LocalVolumeSource{Path: "/mnt/disk"}}
	paths := func(p *corev1.Pod) {
		for i, path := range []string{"/srv/one", "/srv/two"} {
			name := fmt.Sprint("v", i)
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: path}}})
			p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: name, MountPath: path})
		}
		p.Finalizers = []string{"example.com/a", "example.com/b"}
	}
	res := run(t, Options{}, node("node-a"), node("node-b"),
		pod("db", "aaaaa", "node-a", withVolume(claim("db-0"), false), paths), pod("db", "bbbbb", "node-b", withVolume(claim("db-1"), false)),
		volume("db-0", "kubernetes.io/hostname", "node-a", disk), volume("db-1", "kubernetes.io/hostname", "node-b", disk))
	for kind, want := range map[string]string{"local-volume": "pv-db-0, pv-db-1", "host-path": "/srv/one and /srv/two", "pod-finalizer": "example.com/a and example.com/b"} {
		if f := find(res, kind); f == nil || !strings.Contains(f.Text, want) {
			t.Errorf("%s: %+v", kind, f)
		}
	}
	if f := find(res, "local-volume"); f.Check != "kubectl get pv pv-db-0 pv-db-1" {
		t.Error(f.Check)
	}
}

func TestReplicasThatGoTogether(t *testing.T) {
	nodes := []runtime.Object{node("node-a"), node("node-b"), node("node-c")}
	three := func(on ...string) (out []runtime.Object) {
		for i, n := range on {
			out = append(out, pod("web", fmt.Sprint("aaaa", i), n))
		}
		return out
	}
	loose := budget("web", 0, 3, 3, 3)
	for name, tc := range map[string]struct {
		opt  Options
		objs []runtime.Object
		kind string
		text string
	}{
		"all on one node":                 {Options{Node: "node-a"}, three("node-a", "node-a", "node-a"), "all-on-one-node", "All 3 ready pods of deployment/prod/web are on node node-a"},
		"a budget that lets all go":       {Options{Node: "node-a"}, append(three("node-a", "node-a", "node-a"), loose), "all-on-one-node", ""},
		"the only one that is ready":      {Options{Node: "node-a"}, append(three("node-a"), pod("web", "bbbbb", "node-b", notReady)), "all-on-one-node", "The only ready pod of deployment/prod/web"},
		"on nodes that are drained":       {Options{}, three("node-a", "node-b"), "no-budget", "Nothing waits until a moved pod is ready"},
		"one of them on another node":     {Options{Node: "node-a"}, three("node-a", "node-b"), "", ""},
		"a budget holds them":             {Options{}, append(three("node-a", "node-a", "node-a"), budget("web", 2, 3, 3, 1)), "", ""},
		"a budget for one of one":         {Options{}, append(three("node-a"), budget("web", 0, 1, 1, 1)), "single-replica", "its budget lets that one go"},
		"a budget that holds the one pod": {Options{}, append(three("node-a"), budget("web", 1, 1, 1, 0)), "budget-never", ""},
	} {
		res := run(t, tc.opt, append(tc.objs, nodes...)...)
		inTheGuide(t, guide(t), res)
		if tc.kind == "" && len(res.Findings) > 0 {
			t.Errorf("%s: %s", name, text(res))
		} else if f := find(res, tc.kind); tc.kind != "" && (f == nil || !strings.Contains(f.Text, tc.text) || len(res.Findings) != 1) {
			t.Errorf("%s: %s", name, text(res))
		}
	}
	// Without the budgets nobody can say that there is none.
	c := client(append(three("node-a", "node-a"), nodes...)...)
	deny(c, "poddisruptionbudgets")
	res, err := Run(context.Background(), c, Options{Now: now})
	if err != nil || len(res.Findings) != 0 || !strings.Contains(res.verdict(), "not complete. Not checked: poddisruptionbudgets") {
		t.Errorf("%v %s", err, text(res))
	}
}

// With no other node, only-node says for all of them that they are down.
func TestReplicasOnTheOnlyNode(t *testing.T) {
	pods := []runtime.Object{pod("web", "aaaaa", "node-a"), pod("web", "bbbbb", "node-a"), pod("api", "aaaaa", "node-a"), pod("api", "bbbbb", "node-a")}
	for name, tc := range map[string]struct {
		nodes []runtime.Object
		want  string // the kinds that are about the replicas
	}{
		"one node":                  {[]runtime.Object{node("node-a")}, "only-node"},
		"the other one is cordoned": {[]runtime.Object{node("node-a"), node("node-b", func(n *corev1.Node) { n.Spec.Unschedulable = true })}, "only-node"},
		"two nodes":                 {[]runtime.Object{node("node-a"), node("node-b")}, "all-on-one-node all-on-one-node"},
	} {
		res := run(t, Options{Node: "node-a"}, append(slices.Clone(pods), tc.nodes...)...)
		var got []string
		for _, f := range res.Findings {
			if f.Kind == "only-node" || f.Kind == "all-on-one-node" {
				got = append(got, f.Kind)
			}
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: %v\n%s", name, got, text(res))
		}
	}
}

// Kubernetes asks for v1 Endpoints itself, so every new cluster has this metric.
func TestDeprecatedVersionThatKubernetesUses(t *testing.T) {
	const line = `apiserver_requested_deprecated_apis{group="%s",removed_release="%s",resource="%s",subresource="",version="v1"} 1` + "\n"
	ask := func(group, gone, resource string) *Finding {
		res := run(t, Options{To: "1.40", Metrics: func(context.Context) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(fmt.Sprintf(line, group, gone, resource))), nil
		}}, node("node-a"))
		inTheGuide(t, guide(t), res)
		return find(res, "deprecated-api")
	}
	if f := ask("", "", "endpoints"); f == nil || f.Level != Note || strings.Contains(f.Text, "Somebody") || !strings.Contains(f.Text, "Kubernetes itself asks for endpoints") || !strings.Contains(f.Next, "nothing to do") || strings.Contains(f.Next, "find the client") {
		t.Errorf("endpoints: %+v", f)
	}
	if f := ask("", "", "componentstatuses"); f == nil || !strings.Contains(f.Next, "find the client") {
		t.Errorf("componentstatuses: %+v", f)
	}
	if f := ask("", "1.39", "endpoints"); f == nil || f.Level != Hurts || !strings.Contains(f.Next, "find the client") {
		t.Errorf("a version that goes: %+v", f)
	}
	if f := ask("example.com", "", "endpoints"); f == nil || !strings.Contains(f.Next, "find the client") {
		t.Errorf("another group: %+v", f)
	}
}

func TestWebhookThatIsDownAlready(t *testing.T) {
	base := []runtime.Object{node("node-a"), node("node-b"), pod("web", "aaaaa", "node-a"), pod("web", "bbbbb", "node-b"), budget("web", 1, 2, 2, 1)}
	sick := pod("guard", "aaaaa", "node-b", notReady)
	noSelector := service("guard")
	noSelector.Spec.Selector = nil
	early := service("guard")
	early.Spec.PublishNotReadyAddresses = true
	for name, tc := range map[string]struct {
		ns, resource string
		objs         []runtime.Object
		level        Level
		text         string
	}{
		"no ready pod":             {"prod", "pods", []runtime.Object{sick, service("guard")}, Hurts, "Service prod/guard has no ready pod"},
		"no Service":               {"prod", "pods", nil, Hurts, "its Service prod/guard does not exist"},
		"asked for evictions":      {"prod", "pods/eviction", nil, Blocks, "the drain cannot evict the pods"},
		"asked for everything":     {"prod", "*/*", nil, Blocks, "the drain cannot evict the pods"},
		"only another namespace":   {"shop", "pods", nil, "", ""},
		"a Service with no pods":   {"prod", "pods", []runtime.Object{noSelector}, "", ""},
		"asked for something else": {"prod", "pods/status", nil, "", ""},
	} {
		h := hook("guard", tc.ns)
		h.Webhooks[0].Rules[0].Resources = []string{tc.resource}
		res := run(t, Options{}, append(append(tc.objs, h), base...)...)
		inTheGuide(t, guide(t), res)
		f := find(res, "webhook-down")
		if tc.level == "" && f != nil || tc.level != "" && (f == nil || f.Level != tc.level || !strings.Contains(f.Text, tc.text)) {
			t.Errorf("%s: %s", name, text(res))
		}
	}
	// Nobody knows whether pods that are not ready answer, when the Service lists them.
	res := run(t, Options{}, append(base, sick, early, hook("guard", "prod"))...)
	if find(res, "webhook-down") != nil || !strings.Contains(strings.Join(res.Blind(Hurts), " "), "webhook check.guard.io") {
		t.Error(text(res))
	}
	// A selector by another label needs the namespaces.
	h := hook("guard", "prod")
	h.Webhooks[0].NamespaceSelector.MatchLabels = map[string]string{"team": "a"}
	c := client(append(base, h)...)
	deny(c, "namespaces")
	res, err := Run(context.Background(), c, Options{Now: now})
	if err != nil || fmt.Sprint(res.Blind(Hurts)) != "[namespaces]" {
		t.Errorf("%v %s", err, text(res))
	}
}

// Two webhooks of one configuration have two Services, and both are named.
func TestEveryWebhookOfAConfiguration(t *testing.T) {
	h := hook("guard", "shop")
	h.Webhooks = append(h.Webhooks, hook("other", "shop").Webhooks[0])
	res := run(t, Options{}, node("node-a"), node("node-b"), pod("guard", "aaaaa", "node-a"), service("guard"), pod("other", "aaaaa", "node-b"), service("other"), h)
	n := 0
	for _, f := range res.Findings {
		if f.Kind == "webhook-one-node" {
			n++
		}
	}
	if n != 2 {
		t.Error(text(res))
	}
}

func TestVirtualNodeIsNotTooOld(t *testing.T) {
	for _, change := range []func(*corev1.Node){
		func(n *corev1.Node) {
			n.Labels["type"], n.Status.NodeInfo.KubeletVersion = "virtual-kubelet", "v1.25.0"
		},
		func(n *corev1.Node) { n.Status.NodeInfo.KubeletVersion = "v1.25.0-vk-azure-aci-1.6.2" },
	} {
		if f := find(run(t, Options{}, node("node-a"), node("virtual", change)), "kubelet-too-old"); f != nil {
			t.Errorf("%+v", f)
		}
	}
}

// An answer that misses something important says so where the verdict stands.
func TestNoCleanVerdictWithAGap(t *testing.T) {
	c := client(node("node-a"), node("node-b"))
	c.PrependReactor("get", "version", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{}, "", nil)
	})
	deny(c, "persistentvolumes")
	res, err := Run(context.Background(), c, Options{Now: now})
	if err != nil || !strings.Contains(res.verdict(), "not complete. Not checked: the version of the API server, persistentvolumes") {
		t.Errorf("%v %s", err, text(res))
	}
	// With --to the check still has to say that it does not know where the cluster is.
	res, err = Run(context.Background(), c, Options{Now: now, To: "1.36"})
	if err != nil || !strings.Contains(text(res), "whether 1.36 is newer") {
		t.Errorf("%v %s", err, text(res))
	}
	if res := run(t, Options{To: "1.36"}, node("node-a")); strings.Contains(text(res), "whether 1.36 is newer") {
		t.Error(text(res))
	}
	if res := run(t, Options{}, node("node-a")); strings.Contains(res.verdict(), "complete") {
		t.Error("the metrics alone do not count: " + res.verdict())
	}
}

// spread makes a cluster in which every pod keeps away from its sisters in a zone.
func spread(nodes, pods int) (objs []runtime.Object) {
	for i := range nodes {
		objs = append(objs, node(fmt.Sprintf("n-%d", i), func(n *corev1.Node) { n.Labels["zone"] = fmt.Sprint(i % 3) }))
	}
	for i := range pods {
		objs = append(objs, pod(fmt.Sprintf("app-%d", i/3), fmt.Sprintf("x%04d", i), fmt.Sprintf("n-%d", i%nodes), func(p *corev1.Pod) {
			apart(p)
			p.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0].TopologyKey = "zone"
		}))
	}
	return objs
}

func TestBigCluster(t *testing.T) {
	c := client(spread(500, 5000)...)
	start := time.Now()
	res, err := Run(context.Background(), c, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	t.Logf("500 nodes and 5000 pods: %s, %d findings", took, len(res.Findings))
	if took > 30*time.Second { // seconds on an idle machine, and minutes before the index
		t.Errorf("500 nodes and 5000 pods took %s", took)
	}
}

func TestWhenTheTimeRunsOut(t *testing.T) {
	wait := func(ctx context.Context) (io.ReadCloser, error) { <-ctx.Done(); return nil, ctx.Err() }
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	res, err := Run(ctx, client(spread(6, 12)...), Options{Now: now, Metrics: wait})
	if err != nil || !strings.Contains(res.verdict(), "Not checked: the room on the other nodes") || !strings.Contains(text(res), "the time ran out): whether the pods of 6 of 6 node(s)") {
		t.Fatalf("%v %s", err, text(res))
	}
	ctx, stop := context.WithCancel(context.Background())
	stopping := func(ctx context.Context) (io.ReadCloser, error) { stop(); return wait(ctx) }
	if _, err := Run(ctx, client(spread(6, 12)...), Options{Now: now, Metrics: stopping}); err != context.Canceled {
		t.Errorf("stopped by the user: %v", err)
	}
}

package changes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

var testNow = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) metav1.Time { return metav1.Time{Time: testNow.Add(-d)} }

func meta(name string, age time.Duration, edits ...metav1.ManagedFieldsEntry) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: ago(age), ManagedFields: edits}
}

func edit(manager, sub string, age time.Duration) metav1.ManagedFieldsEntry {
	t, owns := ago(age), `{"f:metadata":{},"f:spec":{"f:template":{"f:spec":{}}}}`
	if sub == "scale" {
		owns = `{"f:spec":{"f:replicas":{}}}`
	}
	return metav1.ManagedFieldsEntry{Manager: manager, Subresource: sub, Time: &t, FieldsV1: metav1.NewFieldsV1(owns)}
}

func template(image string, env ...corev1.EnvVar) corev1.PodTemplateSpec {
	return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image, Env: env,
		Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{"memory": resource.MustParse("256Mi")}}}}}}
}

func replicaSet(owner, name string, revision int, age time.Duration, t corev1.PodTemplateSpec) *appsv1.ReplicaSet {
	yes := true
	m := meta(name, age)
	m.Annotations = map[string]string{"deployment.kubernetes.io/revision": fmt.Sprint(revision)}
	m.OwnerReferences = []metav1.OwnerReference{{Kind: "Deployment", Name: owner, Controller: &yes}}
	return &appsv1.ReplicaSet{ObjectMeta: m, Spec: appsv1.ReplicaSetSpec{Template: t}}
}

func deployment(name string, age time.Duration, edits ...metav1.ManagedFieldsEntry) *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: meta(name, age, edits...)}
}

func prod() *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod"}}
}

var eventCount int

func event(kind, name, reason, message string, age time.Duration) *corev1.Event {
	eventCount++
	ns := "prod"
	if kind == "Node" {
		ns = "default"
	}
	return &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("e-%d", eventCount), Namespace: ns}, InvolvedObject: corev1.ObjectReference{Kind: kind, Namespace: map[bool]string{true: "", false: ns}[kind == "Node"], Name: name},
		Reason: reason, Message: message, LastTimestamp: ago(age)}
}

func dyn(objs ...runtime.Object) *dynfake.FakeDynamicClient {
	return dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		crdGVR: "CustomResourceDefinitionList", {Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}: "ApplicationList",
	}, objs...)
}

func list(t *testing.T, c *fake.Clientset, opt Options) *Result {
	t.Helper()
	opt.Now = testNow
	if opt.Dynamic == nil {
		opt.Dynamic = dyn()
	}
	r, err := List(context.Background(), c, opt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func lines(r *Result) string {
	var out []string
	for _, c := range r.Changes {
		out = append(out, c.At.Format("15:04")+" "+c.Object+" "+c.says())
	}
	return strings.Join(out, "\n")
}

func check(t *testing.T, got, want string) {
	t.Helper()
	if got != strings.TrimSpace(want) {
		t.Errorf("got\n%s\nwant\n%s", got, strings.TrimSpace(want))
	}
}

func TestVersionsOfWorkloads(t *testing.T) {
	secret := corev1.EnvVar{Name: "DB_PASSWORD", Value: "hunter2hunter2"}
	yes := true
	rev := func(name string, n int64, age time.Duration, image string) *appsv1.ControllerRevision {
		m := meta(name, age)
		m.OwnerReferences = []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", Controller: &yes}}
		raw, _ := json.Marshal(map[string]any{"spec": map[string]any{"template": template(image)}})
		return &appsv1.ControllerRevision{ObjectMeta: m, Revision: n, Data: runtime.RawExtension{Raw: raw}}
	}
	c := fake.NewSimpleClientset(
		deployment("web", 48*time.Hour, edit("argocd-controller", "", 30*time.Minute), edit("kube-controller-manager", "", 5*time.Minute), edit("kubelet", "status", time.Minute)),
		replicaSet("web", "web-a", 1, 48*time.Hour, template("web:1")),
		replicaSet("web", "web-b", 2, 24*time.Hour, template("web:2")),
		replicaSet("web", "web-c", 3, 30*time.Minute, template("web:3", secret)),
		// Scale events of the rollout are no news.
		event("Deployment", "web", "ScalingReplicaSet", "Scaled up replica set web-c from 0 to 3", 30*time.Minute),
		event("Deployment", "web", "ScalingReplicaSet", "Scaled down replica set web-b from 3 to 0", 29*time.Minute),
		// A new Deployment is one line.
		deployment("fresh", time.Hour, edit("kubectl-create", "", time.Hour)), replicaSet("fresh", "fresh-a", 1, time.Hour-time.Second, template("fresh:1")),
		// The old versions were cleaned up.
		deployment("lone", 48*time.Hour), replicaSet("lone", "lone-z", 9, 50*time.Minute, template("lone:9")),
		// Nothing happened here.
		deployment("quiet", 48*time.Hour, edit("helm", "", 47*time.Hour)), replicaSet("quiet", "quiet-a", 1, 48*time.Hour, template("quiet:1")),
		&appsv1.StatefulSet{ObjectMeta: meta("db", 48*time.Hour)}, rev("db-1", 1, 48*time.Hour, "db:1"), rev("db-2", 2, 40*time.Minute, "db:2"),
	)
	r := list(t, c, Options{})
	check(t, lines(r), `
11:30 deployment/prod/web new version, revision 3: image of app: web:2 to web:3, env DB_PASSWORD of app (by argocd-controller)
11:20 statefulset/prod/db new version, revision 2: image of app: db:1 to db:2
11:10 deployment/prod/lone new version, revision 9, and the version before is gone, so what changed is not known
11:00 deployment/prod/fresh created (by kubectl-create)`)
	if b, _ := json.Marshal(r); strings.Contains(string(b), "hunter2") {
		t.Error("the value of a variable is in the list")
	}
}

// revision is a ControllerRevision of a StatefulSet or DaemonSet.
func revision(kind, owner string, n int64, age time.Duration, image string, edits ...metav1.ManagedFieldsEntry) *appsv1.ControllerRevision {
	yes := true
	m := meta(owner+"-"+strings.ReplaceAll(image, ":", "-"), age, edits...)
	m.OwnerReferences = []metav1.OwnerReference{{Kind: kind, Name: owner, Controller: &yes}}
	raw, _ := json.Marshal(map[string]any{"spec": map[string]any{"template": template(image)}})
	return &appsv1.ControllerRevision{ObjectMeta: m, Revision: n, Data: runtime.RawExtension{Raw: raw}}
}

func undated(r *Result) string {
	var out []string
	for _, u := range r.Undated {
		out = append(out, u.Object+" "+u.says())
	}
	return strings.Join(out, "\n")
}

// A rollback of a StatefulSet or DaemonSet takes an old ControllerRevision again.
func TestRollbackWithoutAnEvent(t *testing.T) {
	const controller = "kube-controller-manager"
	db := func(name string, edits ...metav1.ManagedFieldsEntry) *appsv1.StatefulSet {
		return &appsv1.StatefulSet{ObjectMeta: meta(name, 48*time.Hour, edits...)}
	}
	agent := func(name string) *appsv1.DaemonSet { return &appsv1.DaemonSet{ObjectMeta: meta(name, 48*time.Hour)} }
	c := fake.NewSimpleClientset(
		// The controller wrote the new number into the old revision.
		db("db", edit("kubectl", "", 25*time.Minute)), revision("StatefulSet", "db", 3, 48*time.Hour, "db:1", edit(controller, "", 25*time.Minute)), revision("StatefulSet", "db", 2, 24*time.Hour, "db:2"),
		// Nothing says when.
		agent("agent"), revision("DaemonSet", "agent", 7, 48*time.Hour, "agent:1"), revision("DaemonSet", "agent", 6, 24*time.Hour, "agent:2"),
		// It was before the window.
		agent("old"), revision("DaemonSet", "old", 3, 48*time.Hour, "old:1", edit(controller, "", 10*time.Hour)), revision("DaemonSet", "old", 2, 24*time.Hour, "old:2"),
		// This one went forward, and its controller also wrote to it later.
		db("fine"), revision("StatefulSet", "fine", 1, 48*time.Hour, "fine:1"), revision("StatefulSet", "fine", 2, 24*time.Hour, "fine:2", edit(controller, "", 25*time.Minute)),
		// The event of a Deployment is gone. A later scaling also writes to its ReplicaSet.
		deployment("web", 48*time.Hour), withEdit(replicaSet("web", "web-a", 3, 48*time.Hour, template("web:1")), edit(controller, "", 40*time.Minute)), replicaSet("web", "web-b", 2, 24*time.Hour, template("web:2")),
		deployment("done", 48*time.Hour), withEdit(replicaSet("done", "done-a", 3, 48*time.Hour, template("done:1")), edit(controller, "", 9*time.Hour)), replicaSet("done", "done-b", 2, 24*time.Hour, template("done:2")),
	)
	r := list(t, c, Options{})
	check(t, lines(r), `
11:35 statefulset/prod/db hint: went back to an older version, now revision 3: image of app: db:2 to db:1. The time is that of the last write to this version, so it was then or before (by kubectl)`)
	check(t, undated(r), `
daemonset/prod/agent went back to an older version, now revision 7: image of app: agent:2 to agent:1. When is not known, only that it was after 2026-09-30 12:00 UTC
deployment/prod/web went back to an older version, now revision 3: image of app: web:2 to web:1. When is not known, only that it was after 2026-09-30 12:00 UTC and not after 2026-10-01 11:20 UTC`)
	if r.Total != 1 {
		t.Errorf("total %d", r.Total)
	}
	var text, md strings.Builder
	r.Text(&text)
	r.Markdown(&md, func(s string) string { return s })
	for _, out := range []string{text.String(), md.String()} {
		if i, j := strings.Index(out, "statefulset/prod/db"), strings.Index(out, "daemonset/prod/agent"); i < 0 || j < i || !strings.Contains(out[i:j], "the time is not known") {
			t.Errorf("the rollback without a time is not apart:\n%s", out)
		}
	}
	// The newest other version was made after this window, and so was the rollback.
	if r = list(t, c, Options{Around: testNow.Add(-40 * time.Hour)}); len(r.Undated) > 0 || r.Total > 0 {
		t.Errorf("before the rollbacks: %v %v", r.Undated, r.Changes)
	}
	// After this window something wrote to the version, so it was then or in the window.
	r = list(t, c, Options{Around: testNow.Add(-2 * time.Hour), Since: 30 * time.Minute})
	if got := undated(r); r.Total > 0 || strings.Count(got, "\n") != 2 || !strings.Contains(got, "statefulset/prod/db") {
		t.Errorf("in between: %v\n%s", r.Changes, got)
	}
}

func withEdit(rs *appsv1.ReplicaSet, e metav1.ManagedFieldsEntry) *appsv1.ReplicaSet {
	rs.ManagedFields = append(rs.ManagedFields, e)
	return rs
}

// A version of the window that is in use again has the number of its second time.
func TestVersionThatWasUsedAgain(t *testing.T) {
	c := fake.NewSimpleClientset(&appsv1.StatefulSet{ObjectMeta: meta("db", 48*time.Hour)}, revision("StatefulSet", "db", 1, 48*time.Hour, "db:1"),
		revision("StatefulSet", "db", 4, 90*time.Minute, "db:2", edit("kube-controller-manager", "", 10*time.Minute)), revision("StatefulSet", "db", 3, 30*time.Minute, "db:3"))
	check(t, lines(list(t, c, Options{})), `
11:50 statefulset/prod/db hint: went back to an older version, now revision 4: image of app: db:3 to db:2. The time is that of the last write to this version, so it was then or before
11:30 statefulset/prod/db new version, revision 3: image of app: db:2 to db:3
10:30 statefulset/prod/db new version, which was used again later: image of app: db:1 to db:2`)
}

func TestRollbackAndScaling(t *testing.T) {
	hpa := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: meta("api", 48*time.Hour),
		Spec:   autoscalingv2.HorizontalPodAutoscalerSpec{MaxReplicas: 9, ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{Kind: "Deployment", Name: "api"}},
		Status: autoscalingv2.HorizontalPodAutoscalerStatus{CurrentReplicas: 7, LastScaleTime: &metav1.Time{Time: testNow.Add(-2 * time.Hour)}}}
	c := fake.NewSimpleClientset(
		// Revision 3 is the old ReplicaSet of revision 1.
		deployment("web", 48*time.Hour), replicaSet("web", "web-a", 3, 48*time.Hour, template("web:1")), replicaSet("web", "web-b", 2, 24*time.Hour, template("web:2")),
		event("Deployment", "web", "ScalingReplicaSet", "Scaled up replica set web-a from 0 to 1", 20*time.Minute),
		event("Deployment", "web", "ScalingReplicaSet", "Scaled down replica set web-b from 3 to 2", 19*time.Minute),
		// By hand.
		deployment("shop", 48*time.Hour, edit("kubectl", "scale", 10*time.Minute)), replicaSet("shop", "shop-a", 1, 48*time.Hour, template("shop:1")),
		event("Deployment", "shop", "ScalingReplicaSet", "Scaled down replica set shop-a from 3 to 0", 10*time.Minute),
		deployment("idle", 48*time.Hour, edit("keda", "scale", 45*time.Minute)),
		// By the autoscaler, which the Deployment repeats.
		hpa, deployment("api", 48*time.Hour), replicaSet("api", "api-a", 1, 48*time.Hour, template("api:1")),
		event("HorizontalPodAutoscaler", "api", "SuccessfulRescale", "New size: 7; reason: cpu resource utilization (percentage of request) above target", 15*time.Minute),
		event("Deployment", "api", "ScalingReplicaSet", "Scaled up replica set api-a from 5 to 7", 15*time.Minute),
	)
	check(t, lines(list(t, c, Options{})), `
11:50 deployment/prod/shop scaled from 3 to 0 replicas (by kubectl)
11:45 hpa/prod/api scaled deployment/api: New size: 7; reason: cpu resource utilization (percentage of request) above target
11:40 deployment/prod/web went back to an older version, now revision 3: image of app: web:2 to web:1
11:15 deployment/prod/idle hint: scaled through the API, and the numbers are not recorded (by keda)
10:00 hpa/prod/api scaled deployment/api, which has 7 replicas now`)
}

func TestClusterObjects(t *testing.T) {
	node := func(name string, age time.Duration) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: ago(age)}}
	}
	cordoned := node("node-2", 48*time.Hour)
	at := ago(25 * time.Minute)
	cordoned.Spec.Taints = []corev1.Taint{{Key: corev1.TaintNodeUnschedulable, TimeAdded: &at}}
	hook := &admissionv1.ValidatingWebhookConfiguration{ObjectMeta: meta("policy", 48*time.Hour, edit("cainjector", "", 5*time.Minute), edit("helm", "", 48*time.Hour))}
	hook.Namespace = ""
	crd := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": "things.example.com", "creationTimestamp": "2026-10-01T11:01:00Z"}}}
	app := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": map[string]any{"name": "shop", "namespace": "argocd"},
		"spec":   map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"}},
		"status": map[string]any{"history": []any{map[string]any{"revision": "9f2c1a7d00112233445566778899aabbccddeeff", "deployedAt": "2026-10-01T11:33:00Z", "initiatedBy": map[string]any{"username": "somebody"}}}}}}
	c := fake.NewSimpleClientset(prod(), node("node-1", 48*time.Hour), cordoned, node("node-9", 50*time.Minute), hook,
		&netv1.NetworkPolicy{ObjectMeta: meta("deny", 35*time.Minute, edit("kubectl-client-side-apply", "", 35*time.Minute))},
		&corev1.ResourceQuota{ObjectMeta: meta("compute", 48*time.Hour, edit("kubectl-edit", "", 45*time.Minute), edit("kube-controller-manager", "status", time.Minute))},
		event("Node", "node-1", "NodeNotSchedulable", "Node node-1 status is now: NodeNotSchedulable", 15*time.Minute),
		event("Node", "node-5", "RemovingNode", "Node node-5 event: Removing Node node-5 from Controller", 12*time.Minute),
		event("Node", "node-1", "Starting", "Starting kubelet.", 11*time.Minute),
	)
	c.Resources = []*metav1.APIResourceList{{GroupVersion: "argoproj.io/v1alpha1", APIResources: []metav1.APIResource{{Name: "applications", Kind: "Application", Namespaced: true, Verbs: metav1.Verbs{"list"}}}}}
	d := dyn(crd, app)
	r := list(t, c, Options{Dynamic: d})
	check(t, lines(r), `
11:55 validatingwebhookconfiguration/policy hint: edited, and what changed is not recorded (by cainjector)
11:48 node/node-5 left the cluster
11:45 node/node-1 cordoned, so no new pods go there
11:35 node/node-2 cordoned, so no new pods go there
11:33 application/argocd/shop synced revision 9f2c1a7d, started by hand
11:25 networkpolicy/prod/deny created (by kubectl-client-side-apply)
11:15 resourcequota/prod/compute hint: edited, and what changed is not recorded (by kubectl-edit)
11:10 node/node-9 joined the cluster
11:01 customresourcedefinition/things.example.com created`)
	if len(r.Unchecked) > 0 || len(r.NotVisible) == 0 {
		t.Errorf("unchecked %v, not visible %v", r.Unchecked, r.NotVisible)
	}

	// One namespace has no cluster objects, and nobody asks for them.
	c.ClearActions()
	r = list(t, c, Options{Dynamic: d, Namespace: "prod"})
	for _, a := range c.Actions() {
		if slices.Contains([]string{"nodes", "validatingwebhookconfigurations"}, a.GetResource().Resource) {
			t.Errorf("%s was read for one namespace", a.GetResource().Resource)
		}
	}
	if got := lines(r); strings.Contains(got, "node/") || !strings.Contains(got, "networkpolicy/prod/deny") || !strings.Contains(strings.Join(r.notes(), " "), "nodes, webhooks") {
		t.Errorf("namespace: %s, %v", got, r.notes())
	}
}

func TestWhatIsGone(t *testing.T) {
	c := fake.NewSimpleClientset(prod(), deployment("web", 48*time.Hour),
		event("Deployment", "web", "Whatever", "", 10*time.Minute),
		event("Deployment", "old", "ScalingReplicaSet", "Scaled down replica set old-a from 1 to 0", 20*time.Minute),
		event("Pod", "old-a-1", "Killing", "", 20*time.Minute))
	if got := lines(list(t, c, Options{})); !strings.Contains(got, "11:40 deployment/prod/old hint: deleted. The time is that of its last event") || strings.Contains(got, "/web") || strings.Contains(got, "pod/") {
		t.Errorf("got %s", got)
	}
	// A refused list does not mean that everything was deleted.
	refuse(c, "deployments", "")
	r := list(t, c, Options{Namespace: "prod"})
	if got := lines(r); strings.Contains(got, "deleted") || !slices.Contains(r.Unchecked, "deployments") {
		t.Errorf("refused: %s, unchecked %v", got, r.Unchecked)
	}
}

// refuse denies a resource in one namespace, "" for the list of all of them.
func refuse(c *fake.Clientset, res, ns string) {
	c.PrependReactor("list", res, func(a k8stesting.Action) (bool, runtime.Object, error) {
		if ns == "*" || a.GetNamespace() == ns || ns == "" && res == "deployments" {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: res}, "", nil)
		}
		return false, nil, nil
	})
}

func TestOnlyOneNamespace(t *testing.T) {
	c := fake.NewSimpleClientset(prod(), &netv1.NetworkPolicy{ObjectMeta: meta("deny", 35*time.Minute)})
	c.PrependReactor("list", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "prod" {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: a.GetResource().Resource}, "", nil)
	})
	r := list(t, c, Options{Fallback: "prod"})
	if !strings.HasPrefix(r.Notice, "only namespace prod was read") || r.Total != 1 || r.Namespace != "prod" {
		t.Errorf("%+v", r)
	}
	if _, err := List(context.Background(), c, Options{Now: testNow, Dynamic: dyn()}); err == nil || !strings.Contains(err.Error(), "-n <namespace>") {
		t.Errorf("without a fallback: %v", err)
	}
	if _, err := List(context.Background(), fake.NewSimpleClientset(), Options{Now: testNow, Dynamic: dyn(), Namespace: "nope"}); err == nil || err.Error() != "namespace nope does not exist" {
		t.Errorf("no namespace: %v", err)
	}
	// An empty list of a namespace that nobody could look at is no answer.
	refusal := func(c *fake.Clientset) *fake.Clientset {
		c.PrependReactor("get", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, "", nil)
		})
		return c
	}
	const gap = "whether namespace nope exists"
	if r := list(t, refusal(fake.NewSimpleClientset()), Options{Namespace: "nope"}); !slices.Contains(r.Unchecked, gap) {
		t.Errorf("unchecked: %v", r.Unchecked)
	}
	there := deployment("api", time.Hour)
	there.Namespace = "nope"
	if r := list(t, refusal(fake.NewSimpleClientset(there)), Options{Namespace: "nope"}); slices.Contains(r.Unchecked, gap) {
		t.Errorf("it has a deployment, unchecked: %v", r.Unchecked)
	}
}

func TestPagesAndOrder(t *testing.T) {
	var objs []runtime.Object
	for i := range 25 {
		objs = append(objs, &netv1.NetworkPolicy{ObjectMeta: meta(fmt.Sprintf("p-%02d", i), time.Duration(i+1)*time.Minute)})
	}
	c := fake.NewSimpleClientset(objs...)
	var names []string
	opt := Options{Limit: 10, Dynamic: dyn()}
	now := testNow
	for page := 0; page < 5; page++ {
		opt.Now = now
		r, err := List(context.Background(), c, opt)
		if err != nil {
			t.Fatal(err)
		}
		if r.Total != 25 || r.Offset != page*10 {
			t.Errorf("page %d: total %d, offset %d", page, r.Total, r.Offset)
		}
		for _, x := range r.Changes {
			names = append(names, x.Object)
		}
		if opt.Page = r.Next; opt.Page == "" {
			break
		}
		now = now.Add(time.Hour) // the window of the first page stays
	}
	if len(names) != 25 || len(slices.Compact(slices.Sorted(slices.Values(names)))) != 25 {
		t.Errorf("%d names: %v", len(names), names)
	}
	r := list(t, c, Options{Around: testNow.Add(-10 * time.Minute), Since: 2 * time.Minute})
	var text bytes.Buffer
	r.Text(&text)
	if r.Order != "oldest-first" || r.Total != 5 || !strings.Contains(text.String(), "10-01 11:50  networkpolicy/prod/p-09\n             created\n10-01 11:50  ---- the time you asked for ----\n10-01 11:51  ") {
		t.Errorf("around: %s", &text)
	}
	for _, bad := range []Options{{Limit: -1}, {Limit: MaxLimit + 1}, {Since: -time.Hour}, {Since: MaxSince + 1}, {Page: "x"}, {Page: cursor{Offset: -1}.String()}, {Around: testNow.Add(time.Hour)}, {Around: testNow.Add(-2 * MaxSince)},
		{Page: cursor{From: ago(time.Hour).Time, To: testNow, Namespace: "a"}.String(), Namespace: "b"}} {
		bad.Now = testNow
		if bad.Check() == nil {
			t.Errorf("%+v is fine", bad)
		}
	}
}

func TestParseTime(t *testing.T) {
	for in, want := range map[string]string{"11:05": "2026-10-01T11:05:00Z", "14:05": "2026-09-30T14:05:00Z", "2026-09-30 14:05": "2026-09-30T14:05:00Z", "2026-09-30 14:05 UTC": "2026-09-30T14:05:00Z", "2026-10-01T10:00:00+02:00": "2026-10-01T08:00:00Z"} {
		if got, err := ParseTime(in, testNow); err != nil || got.UTC().Format(time.RFC3339) != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	if _, err := ParseTime("yesterday", testNow); err == nil {
		t.Error("yesterday is a time")
	}
}

func TestEmptyListAndRefusals(t *testing.T) {
	c := fake.NewSimpleClientset()
	refuse(c, "resourcequotas", "*")
	r := list(t, c, Options{})
	b, _ := json.Marshal(r)
	var text, md bytes.Buffer
	r.Text(&text)
	r.Markdown(&md, func(s string) string { return s })
	if !strings.Contains(string(b), `"changes":[]`) || !strings.Contains(string(b), `"unchecked":["resourcequotas"]`) ||
		!strings.Contains(text.String(), "0 change(s) in the cluster") || !strings.Contains(text.String(), "events live about one hour") || !strings.Contains(md.String(), "events live about one hour") {
		t.Errorf("%s\n%s\n%s", b, &text, &md)
	}
}

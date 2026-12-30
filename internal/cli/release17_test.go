package cli

import (
	"regexp"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
)

// Two branches worked on the same ideas for 1.7. These tests hold them together.

// The certificate of a route is in the list of what is broken, and one without a route is
// a risk. The side and the step are the same.
func TestExpiredCertificateOfARouteFollowsItsIssuer(t *testing.T) {
	ingress := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "shop", CreationTimestamp: ago(time.Hour)}, Spec: netv1.IngressSpec{TLS: []netv1.IngressTLS{{SecretName: "web-tls"}}}}
	cert := func(kind string) *unstructured.Unstructured {
		return customObj("cert-manager.io/v1", "Certificate", "prod", "web", map[string]any{
			"spec": map[string]any{"secretName": "web-tls", "issuerRef": map[string]any{"kind": kind, "name": "internal"}},
			"status": map[string]any{"notBefore": rfc(91 * 24 * time.Hour), "notAfter": rfc(24 * time.Hour), "renewalTime": rfc(30 * 24 * time.Hour),
				"conditions": []any{condAgo("Ready", "False", "Expired", "Certificate expired", 24*time.Hour)}}})
	}
	broken := customObj("cert-manager.io/v1", "ClusterIssuer", "", "internal", map[string]any{"status": map[string]any{"conditions": []any{condAgo("Ready", "False", "ErrInitIssuer", "secret not found", time.Hour)}}})
	works := customObj("cert-manager.io/v1", "ClusterIssuer", "", "internal", map[string]any{"status": map[string]any{"conditions": []any{condAgo("Ready", "True", "Ready", "", time.Hour)}}})
	for name, c := range map[string]struct {
		custom []*unstructured.Unstructured
		side   model.Side
		next   string
	}{
		"the ClusterIssuer is gone":     {[]*unstructured.Unstructured{cert("ClusterIssuer")}, model.SideSetup, "create clusterissuer/internal again"},
		"the ClusterIssuer is broken":   {[]*unstructured.Unstructured{cert("ClusterIssuer"), broken}, model.SideSetup, "repair clusterissuer/internal"},
		"the ClusterIssuer has no part": {[]*unstructured.Unstructured{cert("ClusterIssuer"), works}, model.SideUnclear, "read why cert-manager does not renew Certificate web"},
	} {
		t.Run(name, func(t *testing.T) {
			used := scanAll(t, []runtime.Object{ingress}, c.custom...)
			if len(used.Items) == 0 || used.Items[0].Category != model.CatCertificate {
				t.Fatalf("%+v", used)
			}
			alone := scanAll(t, nil, c.custom...)
			if len(alone.Risks) != 1 {
				t.Fatalf("%+v", alone.Risks)
			}
			it, risk := used.Items[0], alone.Risks[0]
			if it.Who.Side != c.side || !strings.Contains(it.Next, c.next) {
				t.Errorf("%s: %s", it.Who.Side, it.Next)
			}
			if risk.Who.Side != it.Who.Side || !strings.Contains(risk.Next, c.next) {
				t.Errorf("the risk says %s: %s", risk.Who.Side, risk.Next)
			}
		})
	}
}

// A node that went away and comes back is told once: it is not ready since then, or it
// restarted and is ready again.
func TestNodeThatGoesAndComesBack(t *testing.T) {
	pods := func(ready bool) (out []runtime.Object) {
		for _, name := range []string{"dns", "web"} {
			o := onNode("node-a", name, 1, "Unknown", 255, 9*time.Minute)
			if !ready {
				p := o[2].(*corev1.Pod)
				p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: ago(5 * time.Minute)}}
			}
			out = append(out, o...)
		}
		return out
	}
	r, text := scanOf(t, answerLogs(fake.NewSimpleClientset(append(pods(false), node(corev1.ConditionUnknown))...)), nil)
	if len(r.Items) == 0 || r.Items[0].Category != model.CatNodeDown || !strings.Contains(r.Items[0].Cause, "Node node-a is not ready") || strings.Contains(text, "ready again") {
		t.Errorf("while it is away:\n%s", text)
	}
	r, text = scanOf(t, answerLogs(fake.NewSimpleClientset(append(pods(true), nodeReadySince("node-a", 8*time.Minute))...)), nil)
	if len(r.Items) != 0 || !strings.Contains(text, "node node-a, or only its container runtime, restarted at") || !strings.Contains(text, "It is ready again since") || strings.Contains(text, "not ready") {
		t.Errorf("when it is back:\n%s", text)
	}
}

// What began a moment ago is not stuck, and what failed once at the start is over.
func TestTooEarlyToCallItStuck(t *testing.T) {
	same := func(*corev1.Pod) {}
	skip := cronEvent("JobAlreadyActive", "Not starting job because prior execution is running and concurrency policy is Forbid", 3, 100*time.Second, 10*time.Second)
	replaced := func(first time.Duration) []runtime.Object {
		return []runtime.Object{cronEvent("SuccessfulDelete", "Deleted job a", 1, time.Minute, time.Minute), cronEvent("SuccessfulDelete", "Deleted job b", 1, first, first)}
	}
	quiet := func(name string) bool {
		var objs []runtime.Object
		switch name {
		case "Forbid":
			objs = cronRuns(batchv1.ForbidConcurrent, 2*time.Minute, same, skip)
		case "Replace":
			objs = cronRuns(batchv1.ReplaceConcurrent, time.Minute, same, replaced(2*time.Minute)...)
		case "Replace for long":
			objs = cronRuns(batchv1.ReplaceConcurrent, time.Minute, same, replaced(6*time.Minute)...)
		}
		return len(said(t, objs, nil, "cronjob", "settle").Hypotheses) == 0
	}
	if !quiet("Forbid") || !quiet("Replace") || quiet("Replace for long") {
		t.Errorf("Forbid %v, Replace %v, for long %v", quiet("Forbid"), quiet("Replace"), quiet("Replace for long"))
	}
	const failed = "dial tcp 10.0.0.5:5432: connect: connection refused"
	for log, blamed := range map[string]bool{
		failed: true,
		failed + "\nGET /a 200\nGET /b 200\nGET /c 200": false,
		failed + "\nconnected to the database":          false,
	} {
		objs := append(adds(notReady("api", nil), same), event("api-abc12-x1", "Unhealthy", "Readiness probe failed: ", 9))
		res := said(t, objs, map[string]string{"prod/app": log}, "deployment", "api")
		if top := topHypothesis(res); (top != nil && top.Category == model.CatUpstream) != blamed {
			t.Errorf("%q: %+v", log, top)
		}
	}
	// The pod may still be starting, so a scan only says so.
	young := notReady("api", nil)
	young.age = 20 * time.Second
	r, text := scanOf(t, answerLogs(fake.NewSimpleClientset(adds(young, same)...)), nil)
	if len(r.Items) != 0 || len(r.TooEarly) != 1 {
		t.Errorf("%s", text)
	}
}

// stepRE is an object with its kind, as a next step has to name one.
var stepRE = regexp.MustCompile(`\b[a-z]+/[a-z0-9][\w.-]*|\b(?:ConfigMap|Secret|Service|Certificate|NetworkPolicy|node) [a-z0-9]`)

func TestEveryNextStepOfAScanNamesItsObject(t *testing.T) {
	broken := func(name string, st corev1.ContainerStatus) []runtime.Object {
		w := notReady(name, nil)
		st.Name = "app"
		w.status.ContainerStatuses = []corev1.ContainerStatus{st}
		return adds(w, func(*corev1.Pod) {})
	}
	var objs []runtime.Object
	for _, o := range [][]runtime.Object{
		broken("image", corev1.ContainerStatus{State: waiting("ImagePullBackOff", `Back-off pulling image "app:9": not found`)}),
		broken("crash", corev1.ContainerStatus{RestartCount: 5, State: waiting("CrashLoopBackOff", "back-off")}),
		broken("config", corev1.ContainerStatus{State: waiting("CreateContainerConfigError", `configmap "settings" not found`)}),
		broken("command", corev1.ContainerStatus{State: waiting("RunContainerError", `exec: "serve": executable file not found in $PATH`)}),
		broken("slow", corev1.ContainerStatus{}),
	} {
		objs = append(objs, o...)
	}
	pending := healthy("pending")
	pending.status = corev1.PodStatus{Phase: corev1.PodPending}
	pending.spec.NodeSelector = map[string]string{"disk": "ssd"}
	objs = append(objs, adds(pending, func(p *corev1.Pod) { p.Spec.NodeName = "" })...)
	objs = append(objs, event("pending-abc12-x1", "FailedScheduling", "0/3 nodes are available: 3 node(s) didn't match Pod's node affinity/selector.", 4))
	r := scanAll(t, objs, ks("chart", "", condAgo("Ready", "False", "BuildFailed", "kustomize build failed: no such file", time.Hour)))
	if len(r.Items) < 6 {
		t.Errorf("%d items", len(r.Items))
	}
	for _, it := range r.Items {
		for _, step := range []string{it.Next, r.WithoutLogs().Items[0].Next} {
			if step != "" && !stepRE.MatchString(step) {
				t.Errorf("%s: %q", it.Target, step)
			}
		}
	}
}

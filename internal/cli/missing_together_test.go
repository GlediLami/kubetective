package cli

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/scan"
)

// needsObject is a workload whose container does not start, in the words of the kubelet.
func needsObject(name, message string) workload {
	w := healthy(name)
	w.status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting("CreateContainerConfigError", message)}}}
	return w
}

func movedTo(ns string, objs []runtime.Object) []runtime.Object {
	for _, o := range objs {
		o.(interface{ SetNamespace(string) }).SetNamespace(ns)
	}
	return objs
}

func groupLines(r *scan.Result) string {
	var out []string
	for _, g := range r.Groups {
		out = append(out, g.ID+": "+strings.ReplaceAll(strings.Join(g.Workloads, " "), "deployment/", ""))
	}
	return strings.Join(out, "\n")
}

func TestWorkloadsThatMissTheSameObject(t *testing.T) {
	const env, license = `configmap "env" not found`, `secret "license" not found`
	noKey := func(key string) string { return "couldn't find key " + key + " in ConfigMap prod/env" }
	all := func(ws ...workload) (out []runtime.Object) {
		for _, w := range ws {
			out = append(out, withoutTraffic(w)...)
		}
		return out
	}
	for name, c := range map[string]struct {
		objs []runtime.Object
		want string
		says []string
	}{
		"one ConfigMap": {all(needsObject("a", env), needsObject("b", env), needsObject("c", env), healthy("d")), "configmap/prod/env: prod/a prod/b prod/c",
			[]string{"3 of 3 broken workloads need ConfigMap env, which does not exist", "who acts: workload owner", "next: create ConfigMap env in namespace prod"}},
		"one Secret": {all(needsObject("a", license), needsObject("b", license)), "secret/prod/license: prod/a prod/b",
			[]string{"2 of 2 broken workloads need Secret license, which does not exist"}},
		"keys of one ConfigMap": {all(needsObject("a", noKey("HOST")), needsObject("b", noKey("PORT"))), "configmap/prod/env: prod/a prod/b",
			[]string{"ConfigMap env in namespace prod does not have the keys HOST, PORT", "next: add the keys HOST, PORT to ConfigMap env"}},
		"two objects":                  {all(needsObject("a", env), needsObject("b", license)), "", nil},
		"a ConfigMap and a Secret":     {all(needsObject("a", env), needsObject("b", `secret "env" not found`)), "", nil},
		"the same name in two places":  {append(all(needsObject("a", env)), movedTo("test", all(needsObject("b", env)))...), "", nil},
		"two faults, two groups":       {all(needsObject("a", env), needsObject("b", env), needsObject("c", license), needsObject("d", license)), "configmap/prod/env: prod/a prod/b\nsecret/prod/license: prod/c prod/d", nil},
		"another fault is not in it":   {all(needsObject("a", env), needsObject("b", env), brokenImage("c")), "configmap/prod/env: prod/a prod/b", []string{"2 of 3 broken workloads need", "1 problem(s) below belong to none of these"}},
		"a longer name is another one": {all(needsObject("a", env), needsObject("b", `configmap "env-b" not found`)), "", nil},
	} {
		t.Run(strings.ReplaceAll(name, " ", "-"), func(t *testing.T) {
			r, text := scanText(t, c.objs)
			if got := groupLines(r); got != c.want {
				t.Errorf("groups:\n%s\nwant\n%s\n%s", got, c.want, text)
			}
			for _, s := range c.says {
				if !strings.Contains(text, s) {
					t.Errorf("misses %q:\n%s", s, text)
				}
			}
		})
	}
}

// One container waits for the ConfigMap, and the other one crashes by itself. Both faults
// are named, whichever of them is the first.
func TestMissingObjectDoesNotHideAnotherFault(t *testing.T) {
	both := needsObject("a", `configmap "env" not found`)
	both.spec.Containers = append(both.spec.Containers, corev1.Container{Name: "proxy", Image: "proxy:1"})
	both.status.ContainerStatuses = append(both.status.ContainerStatuses, corev1.ContainerStatus{Name: "proxy", RestartCount: 9, State: waiting("CrashLoopBackOff", "back-off 5m0s restarting failed container"),
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 3, Reason: "Error", StartedAt: ago(200e9), FinishedAt: ago(190e9)}}})
	objs := append(withoutTraffic(both), withoutTraffic(needsObject("b", `configmap "env" not found`))...)
	if _, text := scanText(t, objs); strings.Count(text, `it has another fault too: Missing ConfigMap "env"`) != 1 || !strings.Contains(text, "Application crash loop") {
		t.Errorf("%s", text)
	}

	both.status.ContainerStatuses[1] = corev1.ContainerStatus{Name: "proxy", State: waiting("ImagePullBackOff", "Back-off pulling image")}
	objs = append(withoutTraffic(both), withoutTraffic(needsObject("b", `configmap "env" not found`))...)
	objs = append(objs, event("a-abc12-x1", "Failed", `Error: configmap "env" not found`, 12))
	r, text := scanText(t, objs)
	if groupLines(r) != "configmap/prod/env: prod/a prod/b" || strings.Count(text, "it has another fault too: Image pull failure") != 1 {
		t.Errorf("%s", text)
	}
}

// An event about an object that is there by now is history.
func TestTheObjectThatIsMissingNow(t *testing.T) {
	w := needsObject("pay", `configmap "second" not found`)
	res := diagnose(t, cluster([]runtime.Object{event("pay-abc12-x1", "Failed", `Error: configmap "first" not found`, 12)}, w), "deployment", "pay")
	wantTop(t, res, model.CatMissingConfig, `Missing ConfigMap "second"`)
}

// withoutTraffic has no Service, so nothing but the pod is broken.
func withoutTraffic(w workload) []runtime.Object { return withPods(w)[:3] }

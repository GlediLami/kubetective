package scan

import (
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/pkg/api"
)

// startingNow is a pod that did not have the time to get ready.
func startingNow(p *corev1.Pod) {
	p.CreationTimestamp = ago(20 * time.Second)
	p.Status = corev1.PodStatus{Phase: corev1.PodPending}
}

// What a scan holds back is no member of a group and no healthy pod in its numbers.
// The group names it, because it may belong there in a minute.
func TestHeldBackPodsAndGroups(t *testing.T) {
	const fact = "too early to say for 2 more, which count for neither side: deployment/prod/new-0, deployment/prod/new-1"
	for name, c := range map[string]struct {
		broken       int
		young        string // the node of two pods
		groups, fact string
	}{
		"on the node of the group": {4, "node-7", "node/node-7 comparison 4/4 4/36 bad-0,bad-1,bad-2,bad-3", fact},
		"on another node":          {4, "node-2", "node/node-7 comparison 4/4 4/36 bad-0,bad-1,bad-2,bad-3", ""},
		"they make no group":       {2, "node-7", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			objs, by := fleet(), map[string]*api.InvestigationResult{}
			for i := range c.broken {
				n := fmt.Sprintf("bad-%d", i)
				objs, by[n] = append(objs, pod(n, of(n), on("node-7"), crashing)), probeFails(n, fmt.Sprintf("node-%d", i))
			}
			for i := range 2 {
				n := fmt.Sprintf("new-%d", i)
				objs = append(objs, pod(n, of(n), on(c.young), startingNow))
			}
			res := newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{Max: 50})
			if got := groupsOf(res); got != c.groups || len(res.TooEarly) != 2 {
				t.Errorf("groups %q, %d too early", got, len(res.TooEarly))
			}
			if text := textOf(res); strings.Contains(text, "count for neither side") != (c.fact != "") || !strings.Contains(text, c.fact) {
				t.Errorf("no %q in\n%s", c.fact, text)
			}
		})
	}
}

func TestHeldBackWorkloadsOfADeploy(t *testing.T) {
	workload := func(name string) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: meta(name, 24*time.Hour), Status: appsv1.DeploymentStatus{Replicas: 1}}
	}
	app := "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: shop, namespace: argocd}\nspec: {destination: {server: \"https://kubernetes.default.svc\", namespace: prod}}\nstatus:\n" +
		"  history: [{revision: abc, deployStartedAt: \"2026-10-01T11:38:00Z\", deployedAt: \"2026-10-01T11:38:00Z\"}]\n  resources:\n"
	var objs []runtime.Object
	for i := range 5 {
		n := fmt.Sprintf("a-%d", i)
		app += fmt.Sprintf("  - {group: apps, kind: Deployment, namespace: prod, name: a-%d, status: Synced}\n", i)
		p := pod(n, of(n), crashing, func(p *corev1.Pod) { p.CreationTimestamp = ago(20 * time.Minute) })
		if i == 4 {
			p = pod(n, of(n), startingNow)
		}
		objs = append(objs, workload(n), p)
	}
	for i := range 12 {
		n := fmt.Sprintf("other-%d", i)
		objs = append(objs, workload(n), pod(n, of(n)))
	}
	res := newWorld(t, objs, app).scan(t, &verdicts{}, Options{})
	if got := groupsOf(res); got != "deploy/application/argocd/shop comparison 4/4 0/12 a-0,a-1,a-2,a-3" || !strings.Contains(textOf(res), "too early to say for 1 more, which count for neither side: deployment/prod/a-4") {
		t.Errorf("got %s\n%s", got, textOf(res))
	}
}

// A node that went down has one line, whatever else a scan finds on it.
func TestRestartOfANodeAndGroups(t *testing.T) {
	lost := func(p *corev1.Pod) {
		crashedOnce(p)
		p.Status.ContainerStatuses[0].LastTerminationState.Terminated.Reason = "Unknown"
		p.Status.ContainerStatuses[0].LastTerminationState.Terminated.ExitCode = 255
	}
	outOfMemory := func(p *corev1.Pod) { // the restart of the node does not explain it
		crashedOnce(p)
		p.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: metav1.Time{Time: now.Add(-11 * time.Minute)}}
	}
	const line = "or only its container runtime, restarted at 2026-10-01 11:49 UTC (11 minutes ago)"
	for name, broken := range map[string]int{"nothing broken": 0, "pods that did not come back": 4} {
		t.Run(name, func(t *testing.T) {
			objs, by := fleet(), map[string]*api.InvestigationResult{}
			for i := range 4 {
				objs = append(objs, pod(fmt.Sprintf("lost-%d", i), of(fmt.Sprintf("lost-%d", i)), on("node-7"), lost))
			}
			objs = append(objs, pod("oom", of("oom"), on("node-7"), outOfMemory))
			for i := range broken {
				n := fmt.Sprintf("bad-%d", i)
				objs, by[n] = append(objs, pod(n, of(n), on("node-7"), crashing)), probeFails(n, "node-7")
			}
			res := newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{Max: 50})
			notes := strings.Join(res.Notes, "\n")
			if len(res.Notes) != 1 || !strings.Contains(notes, "node node-7, "+line) || !strings.Contains(notes, "Next: kubetective investigate node/node-7") {
				t.Errorf("notes %q", res.Notes)
			}
			if text := textOf(res); broken > 0 && (len(res.Groups) != 1 || !strings.Contains(text, "     the node, "+line) || !strings.Contains(text, "5 more workload(s) there restarted and are ready again")) {
				t.Errorf("groups:\n%s", text)
			}
		})
	}
}

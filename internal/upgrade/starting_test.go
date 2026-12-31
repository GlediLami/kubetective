package upgrade

import (
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// starts has a startup probe that gives it 10 minutes, and runs for that long.
func starts(up time.Duration) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		isNotReady(p)
		p.Spec.Containers = []corev1.Container{{Name: "app", StartupProbe: &corev1.Probe{PeriodSeconds: 10, FailureThreshold: 60}}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: ago(up)}}}}
	}
}

// A budget that only waits for a pod to start is not broken. It still blocks.
func TestBudgetThatWaitsForAStart(t *testing.T) {
	for name, c := range map[string]struct {
		second *corev1.Pod
		kind   string
		next   string
	}{
		"within its startup probe": {pod("web", "bbbbb", "node-b", starts(2*time.Minute)), "budget-full", "wait until they are ready"},
		"later than that":          {pod("web", "bbbbb", "node-b", starts(20*time.Minute)), "budget-broken", "repair the pods"},
		"without such a probe":     {pod("web", "bbbbb", "node-b", isNotReady), "budget-broken", "repair the pods"},
	} {
		r := run(t, Options{Node: "node-a"}, node("node-a"), node("node-b"), pod("web", "aaaaa", "node-a"), c.second, budget("web", 1, 1, 2, 0))
		f := find(r, c.kind)
		if f == nil || f.Level != Blocks || !strings.Contains(f.Next, c.next) {
			t.Errorf("%s: %+v", name, r.Findings)
		}
	}
	// One pod starts, and another one is broken.
	r := run(t, Options{Node: "node-a"}, node("node-a"), node("node-b"), pod("web", "aaaaa", "node-a"), pod("web", "bbbbb", "node-b", starts(time.Minute)), pod("web", "ccccc", "node-b", isNotReady), budget("web", 1, 1, 3, 0))
	if find(r, "budget-broken") == nil {
		t.Errorf("a broken pod is hidden: %+v", r.Findings)
	}
}

// The pod of a finished Job is not on the node any more, however it ended.
func TestEndedPodsBlockNoDrain(t *testing.T) {
	ended := func(phase corev1.PodPhase) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			isNotReady(p)
			p.Status.Phase = phase
			p.OwnerReferences = []metav1.OwnerReference{{Kind: "Job", Name: "reindex", Controller: new(bool)}}
		}
	}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "reindex", Namespace: "prod"}, Status: batchv1.JobStatus{Failed: 1, Succeeded: 1}}
	r := run(t, Options{Node: "node-a"}, node("node-a"), node("node-b"), job, pod("reindex", "aaaaa", "node-a", ended(corev1.PodFailed)), pod("reindex", "bbbbb", "node-a", ended(corev1.PodSucceeded)), budget("reindex", 1, 0, 1, 0))
	if len(r.Findings) != 0 {
		t.Errorf("%+v", r.Findings)
	}
}

func isNotReady(p *corev1.Pod) { p.Status.Conditions[0].Status = corev1.ConditionFalse }

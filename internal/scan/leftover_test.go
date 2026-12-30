package scan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func jobIs(name string, change func(*batchv1.Job)) *batchv1.Job {
	j := &batchv1.Job{ObjectMeta: meta(name, 20*time.Minute)}
	change(j)
	return j
}

func jobCond(types ...batchv1.JobConditionType) []batchv1.JobCondition {
	var out []batchv1.JobCondition
	for _, t := range types {
		out = append(out, batchv1.JobCondition{Type: t, Status: corev1.ConditionTrue, Reason: "R", LastTransitionTime: ago(2 * time.Minute)})
	}
	return out
}

// A pod in phase Failed is a fault only while its work is missing.
func TestFailedPodsWhoseWorkIsDone(t *testing.T) {
	two, five := int32(2), int32(5)
	died := func(name, kind, own string) *corev1.Pod {
		return pod(name, owner(kind, own), func(p *corev1.Pod) {
			p.Status = corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(4 * time.Minute)}}}}}
		})
	}
	gone := func(reason string) func(*corev1.Pod) {
		return func(p *corev1.Pod) { evicted(3 * time.Minute)(p); p.Status.Reason = reason }
	}
	web := func(ready, updated int32) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: meta("web", 24*time.Hour), Spec: appsv1.DeploymentSpec{Replicas: &two},
			Status: appsv1.DeploymentStatus{Replicas: 2, ReadyReplicas: ready, UpdatedReplicas: updated}}
	}
	set := func(ready int32) *appsv1.StatefulSet {
		return &appsv1.StatefulSet{ObjectMeta: meta("db", 24*time.Hour), Spec: appsv1.StatefulSetSpec{Replicas: &two}, Status: appsv1.StatefulSetStatus{Replicas: 2, ReadyReplicas: ready}}
	}
	first, second := died("reindex-a", "Job", "reindex"), pod("reindex-b", owner("Job", "reindex"), succeeded)
	busy := pod("reindex-b", owner("Job", "reindex"))
	const early = "job/prod/reindex"
	cases := map[string]struct {
		objs        []runtime.Object
		want, early string
	}{
		"09: the second pod did the work": {[]runtime.Object{first, second, jobIs("reindex", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{Failed: 1, Succeeded: 1, Conditions: jobCond(batchv1.JobSuccessCriteriaMet, batchv1.JobComplete)}
		})}, "", ""},
		"the success criteria are met": {[]runtime.Object{first, jobIs("reindex", func(j *batchv1.Job) {
			j.Spec.Completions = &five
			j.Status = batchv1.JobStatus{Failed: 1, Succeeded: 1, Conditions: jobCond(batchv1.JobSuccessCriteriaMet)}
		})}, "", ""},
		"no condition yet":          {[]runtime.Object{first, second, jobIs("reindex", func(j *batchv1.Job) { j.Status = batchv1.JobStatus{Failed: 1, Succeeded: 1} })}, "", ""},
		"another pod tries":         {[]runtime.Object{first, busy, jobIs("reindex", func(j *batchv1.Job) { j.Status = batchv1.JobStatus{Failed: 1, Active: 1} })}, "", early},
		"it waits for the next try": {[]runtime.Object{first, jobIs("reindex", func(j *batchv1.Job) { j.Status = batchv1.JobStatus{Failed: 1} })}, "", early},
		"some completions are done": {[]runtime.Object{first, second, jobIs("reindex", func(j *batchv1.Job) {
			j.Spec.Completions = &five
			j.Status = batchv1.JobStatus{Failed: 1, Succeeded: 3, Active: 1}
		})}, "", early},
		"an indexed Job goes on": {[]runtime.Object{first, second, jobIs("reindex", func(j *batchv1.Job) {
			mode := batchv1.IndexedCompletion
			j.Spec.Completions, j.Spec.CompletionMode = &five, &mode
			j.Status = batchv1.JobStatus{Failed: 1, Succeeded: 1, Active: 1, CompletedIndexes: "0"}
		})}, "", early},
		"the Job is gone":            {[]runtime.Object{first}, "", ""},
		"a new Job of the same name": {[]runtime.Object{pod("x", owner("Job", "reindex"), evicted(time.Minute), func(p *corev1.Pod) { p.OwnerReferences[0].UID = "old" }), jobIs("reindex", func(j *batchv1.Job) { j.UID = "new"; j.Status.Active = 1 })}, "", ""},
		"the next run worked":        {[]runtime.Object{died("a", "Job", "close-29000000"), job("close-29000000", "close", 9*time.Minute, true), job("close-29000005", "close", 4*time.Minute, false)}, "", ""},

		"the Job failed": {[]runtime.Object{first, jobIs("reindex", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{Failed: 4, Conditions: jobCond(batchv1.JobFailed)}
		})}, "job/prod/reindex 1/1 Failed", ""},
		"it is about to fail": {[]runtime.Object{first, jobIs("reindex", func(j *batchv1.Job) {
			j.Status = batchv1.JobStatus{Failed: 4, Active: 1, Conditions: jobCond(batchv1.JobFailureTarget)}
		})}, "job/prod/reindex 1/1 Failed", ""},
		"an index has no tries left": {[]runtime.Object{first, jobIs("reindex", func(j *batchv1.Job) {
			lost := "3"
			j.Status = batchv1.JobStatus{Failed: 1, Active: 1, FailedIndexes: &lost}
		})}, "job/prod/reindex 1/1 Failed", ""},
		"the next pod is stuck": {[]runtime.Object{first, pod("reindex-b", owner("Job", "reindex"), crashing), jobIs("reindex", func(j *batchv1.Job) { j.Status = batchv1.JobStatus{Failed: 1, Active: 1} })}, "job/prod/reindex 1/1 CrashLoopBackOff", ""},
		"the last run failed":   {[]runtime.Object{died("a", "Job", "close-29000005"), job("close-29000000", "close", 9*time.Minute, false), job("close-29000005", "close", 4*time.Minute, true)}, "cronjob/prod/close 1/1 Failed", ""},

		"evicted and replaced":   {[]runtime.Object{pod("a", of("web"), gone("Evicted")), pod("b", of("web")), pod("c", of("web")), web(2, 2)}, "", ""},
		"the node was shut down": {[]runtime.Object{pod("a", of("web"), gone("NodeShutdown")), pod("b", of("web")), web(2, 2)}, "", ""},
		"preempted":              {[]runtime.Object{pod("a", owner("StatefulSet", "db"), gone("Preempted")), set(2)}, "", ""},
		"scaled to 0 since then": {[]runtime.Object{pod("a", of("web"), gone("Evicted")), &appsv1.Deployment{ObjectMeta: meta("web", time.Hour), Spec: appsv1.DeploymentSpec{Replicas: new(int32)}}}, "", ""},

		"a replica is missing":        {[]runtime.Object{pod("a", of("web"), gone("Evicted")), pod("b", of("web")), web(1, 2)}, "deployment/prod/web 1/2 Evicted", ""},
		"only the old pods are ready": {[]runtime.Object{pod("a", of("web"), gone("OutOfcpu")), pod("b", of("web")), web(2, 0)}, "deployment/prod/web 1/2 OutOfcpu", ""},
		"a member is missing":         {[]runtime.Object{pod("a", owner("StatefulSet", "db"), gone("Preempted")), set(1)}, "statefulset/prod/db 1/1 Preempted", ""},
		"a pod of nobody":             {[]runtime.Object{pod("a", gone("Evicted"))}, "pod/prod/a 1/1 Evicted", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := scanObjects(t, Options{}, c.objs...)
			if got := summary(r); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
			var young []string
			for _, it := range r.TooEarly {
				young = append(young, it.Target.String())
				if !strings.Contains(it.Cause, "began to fail 4 minutes ago, too early to say. Pod reindex-a failed (Failed), and the Job still has tries left") {
					t.Errorf("early = %s", it.Cause)
				}
			}
			if got := strings.Join(young, "; "); got != c.early {
				t.Errorf("too early = %q, want %q", got, c.early)
			}
		})
	}
}

func TestFailedPodsCountWhenTheirJobIsUnread(t *testing.T) {
	c := fake.NewClientset(pod("a", owner("Job", "reindex"), evicted(time.Minute)))
	c.PrependReactor("list", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("forbidden") })
	r, err := Run(context.Background(), c, &verdicts{}, Options{Now: now, Since: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if got := summary(r); got != "job/prod/reindex 1/1 Evicted" {
		t.Errorf("got %q, a Job that nobody could read is no Job that is done", got)
	}
}

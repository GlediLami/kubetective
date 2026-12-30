package cli

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
)

// investigate says the same as a scan about a failed pod whose work is done.
func TestDiagnoseFailedPodsWhoseWorkIsDone(t *testing.T) {
	jobWith := func(reason string, st batchv1.JobStatus) []runtime.Object {
		objs := failedJob("reindex", "", corev1.ContainerStateTerminated{Reason: reason, ExitCode: 1})
		j := objs[0].(*batchv1.Job)
		j.OwnerReferences, j.Status = nil, st
		return objs
	}
	complete := []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	for name, c := range map[string]struct {
		objs []runtime.Object
		note string
	}{
		"done":             {jobWith("Error", batchv1.JobStatus{Failed: 1, Succeeded: 1, Conditions: complete}), "1 pod(s) failed, such as one of job/prod/reindex, and the Job finished its work"},
		"done after OOM":   {jobWith("OOMKilled", batchv1.JobStatus{Failed: 1, Succeeded: 1, Conditions: complete}), "and the Job finished its work"},
		"another pod runs": {jobWith("Error", batchv1.JobStatus{Failed: 1, Active: 1}), "the Job still has tries left. It is too early to say whether it works"},
	} {
		res := diagnose(t, fake.NewSimpleClientset(c.objs...), "job", "reindex")
		if len(res.Hypotheses) > 0 || len(res.Incident.Unexplained) > 0 || res.Incident.Severity != model.SevInfo || !strings.Contains(res.Incident.Note, c.note) {
			t.Errorf("%s: %+v, note %q", name, res.Incident, res.Incident.Note)
		}
	}
	// Whoever asks for the pod itself still learns why it failed.
	if res := diagnose(t, fake.NewSimpleClientset(jobWith("OOMKilled", batchv1.JobStatus{Failed: 1, Succeeded: 1, Conditions: complete})...), "pod", "reindex-p"); len(res.Hypotheses) == 0 {
		t.Error("nothing about the pod that was asked for")
	}
	failed := jobWith("Error", batchv1.JobStatus{Failed: 1, Active: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"}}})
	wantTop(t, diagnose(t, fake.NewSimpleClientset(failed...), "job", "reindex"), model.CatJob, "Job reindex failed")

	web := func(ready int32) []runtime.Object {
		objs := healthy("api").objects()
		objs[0].(*appsv1.Deployment).Status = appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: ready, UpdatedReplicas: 1}
		p := objs[2].(*corev1.Pod).DeepCopy()
		p.Name, p.Status = "api-abc12-old", corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "The node was low on resource: memory.", StartTime: ptr(ago(time.Hour))}
		return append(objs, p)
	}
	if res := diagnose(t, cluster(web(1)), "deployment", "api"); len(res.Hypotheses) > 0 || res.Incident.Severity != model.SevInfo || !strings.Contains(res.Incident.Note, "1 pod(s) failed (Evicted), such as one of deployment/prod/api, and all replicas are ready without it") {
		t.Errorf("replaced: %+v", res.Incident)
	}
	if res := diagnose(t, cluster(web(0)), "deployment", "api"); len(res.Hypotheses) == 0 {
		t.Error("an evicted pod that nothing replaced is no fault any more")
	}
}

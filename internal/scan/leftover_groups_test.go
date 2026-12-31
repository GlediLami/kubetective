package scan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The numbers of a group hold no pod whose work is done and none that still starts.
func TestGroupsWithoutLeftoversAndStarts(t *testing.T) {
	failed := func(st batchv1.JobStatus) func(int) []runtime.Object {
		return func(i int) []runtime.Object {
			n := fmt.Sprintf("job-%d", i)
			return []runtime.Object{pod(n+"-x", owner("Job", n), on("node-7"), evicted(4*time.Minute)), jobIs(n, func(j *batchv1.Job) { j.Status = st })}
		}
	}
	for name, c := range map[string]struct {
		more   func(int) []runtime.Object
		status string
		groups string
		early  int
		fact   bool
	}{
		"finished Jobs":        {more: failed(batchv1.JobStatus{Failed: 1, Succeeded: 1, Conditions: jobCond(batchv1.JobComplete)}), groups: "node/node-7 comparison 4/4 4/36 bad-0,bad-1,bad-2,bad-3"},
		"Jobs with tries left": {more: failed(batchv1.JobStatus{Failed: 1, Active: 1}), groups: "node/node-7 comparison 4/4 4/36 bad-0,bad-1,bad-2,bad-3", early: 3, fact: true},
		"Jobs that failed":     {more: failed(batchv1.JobStatus{Failed: 1, Conditions: jobCond(batchv1.JobFailed)}), groups: "node/node-7 comparison 7/7 4/36 bad-0,bad-1,bad-2,bad-3,job/prod/job-0,job/prod/job-1,job/prod/job-2"},
		"pods that turn out young": {more: func(i int) []runtime.Object {
			n := fmt.Sprintf("new-%d", i)
			return []runtime.Object{pod(n, of(n), on("node-7"), notReadySince(4*time.Minute))}
		}, status: analyze.StatusStarting, groups: "node/node-7 comparison 4/4 4/36 bad-0,bad-1,bad-2,bad-3", early: 3, fact: true},
	} {
		t.Run(name, func(t *testing.T) {
			objs, by := fleet(), map[string]*api.InvestigationResult{}
			for i := range 4 {
				n := fmt.Sprintf("bad-%d", i)
				objs = append(objs, pod(n, of(n), on("node-7"), crashing))
			}
			for i := range 3 {
				objs = append(objs, c.more(i)...)
				if c.status != "" {
					by[fmt.Sprintf("new-%d", i)] = &api.InvestigationResult{Incident: &model.IncidentSummary{Status: c.status, Severity: model.SevInfo}}
				}
			}
			res := newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{Max: 50})
			if got := groupsOf(res); got != c.groups || len(res.TooEarly) != c.early {
				t.Errorf("groups %q, %d too early", got, len(res.TooEarly))
			}
			if text := textOf(res); strings.Contains(text, "too early to say for 3 more, which count for neither side") != c.fact {
				t.Errorf("%s", text)
			}
		})
	}
}

// A node that still ends pods stays in the scan, also when they all run elsewhere now.
func TestNodeThatEndedPodsIsNotHidden(t *testing.T) {
	two := int32(2)
	web := &appsv1.Deployment{ObjectMeta: meta("web", 24*time.Hour), Spec: appsv1.DeploymentSpec{Replicas: &two}, Status: appsv1.DeploymentStatus{Replicas: 2, ReadyReplicas: 2, UpdatedReplicas: 2}}
	pressed := func(typ corev1.NodeConditionType, status corev1.ConditionStatus) *corev1.Node {
		n := node("node-a", "eu-a", "big", true)
		n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: typ, Status: status, LastTransitionTime: ago(5 * time.Minute)})
		return n
	}
	gone := pod("a", of("web"), on("node-a"), evicted(3*time.Minute), func(p *corev1.Pod) {
		p.Status.Reason = ""
		p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: "DeletionByPodGC"})
	})
	byItself := pod("a", of("web"), on("node-a"), evicted(3*time.Minute), func(p *corev1.Pod) { p.Status.Reason = "" })
	out := pod("a", of("web"), on("node-a"), evicted(3*time.Minute))
	for name, c := range map[string]struct {
		dead *corev1.Pod
		node *corev1.Node
		says string
	}{
		"the disk is still full":   {out, pressed(corev1.NodeDiskPressure, corev1.ConditionTrue), "node node-a reports DiskPressure now, and pods of 1 workload(s) ended there: deployment/prod/web."},
		"the node does not report": {gone, node("node-a", "eu-a", "big", false), "node node-a is not ready now"},
		"the pressure is over":     {out, pressed(corev1.NodeDiskPressure, corev1.ConditionFalse), ""},
		"the pod ended by itself":  {byItself, pressed(corev1.NodeDiskPressure, corev1.ConditionTrue), ""},
		"the node is not there":    {out, node("other", "eu-a", "big", true), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := scanObjects(t, Options{}, c.dead, pod("b", of("web"), on("node-b")), pod("c", of("web"), on("node-b")), web, c.node)
			notes, text := strings.Join(r.Notes, "\n"), textOf(r)
			if len(r.Items) != 0 || (notes != "") != (c.says != "") || !strings.Contains(notes, c.says) {
				t.Errorf("items %s, notes %q", summary(r), notes)
			}
			if strings.Contains(text, "nothing is broken") != (c.says == "") || c.says != "" && !strings.Contains(text, "no workload is broken, but 1 node(s) have a problem") {
				t.Errorf("%s", text)
			}
		})
	}
	c := fake.NewClientset(out, pod("b", of("web")), pod("c", of("web")), web)
	c.PrependReactor("get", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "node-a", errors.New("no"))
	})
	r, err := Run(context.Background(), c, &verdicts{}, Options{Now: now, Since: 30 * time.Minute})
	if err != nil || !strings.Contains(textOf(r), "not checked, because they could not be read: nodes") {
		t.Errorf("%v\n%s", err, textOf(r))
	}
}

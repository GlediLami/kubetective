package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
)

// halfDown is a workload with two pods that loses one after the other. One of the two is
// on node-a, which is dead. The other is ready on node-b.
func halfDown(kind, message string) []runtime.Object {
	two := int32(2)
	down := func(p *corev1.Pod) {
		p.Status = *notReady("own", nil).objects()[2].(*corev1.Pod).Status.DeepCopy()
		p.Spec.NodeName, p.CreationTimestamp = "node-a", ago(20*time.Hour)
		p.Status.Conditions[0].LastTransitionTime = ago(11 * time.Minute)
	}
	if kind == "deployment" {
		objs := losesOn("node-b", evictedAt(message, every(2*time.Minute, time.Minute, 6)...)...)
		bad := objs[2].(*corev1.Pod).DeepCopy()
		bad.Name = "own-abc12-bad"
		down(bad)
		dep := objs[0].(*appsv1.Deployment)
		dep.Spec.Replicas, dep.Status = &two, appsv1.DeploymentStatus{Replicas: 2, ReadyReplicas: 1, UpdatedReplicas: 2}
		return append(objs, bad)
	}
	objs := daemonLosing(message)
	for _, o := range objs {
		if e, ok := o.(*corev1.Event); ok {
			e.Source.Host = "node-b"
			if kind == "statefulset" {
				e.InvolvedObject.Name = "own-1"
			}
		}
	}
	down(objs[0].(*corev1.Pod))
	ds := objs[2].(*appsv1.DaemonSet)
	ds.Status.NumberReady, ds.Status.NumberAvailable = 1, 1
	if kind == "statefulset" {
		for i, o := range objs[:2] {
			p := o.(*corev1.Pod)
			p.Name, p.OwnerReferences[0].Kind = fmt.Sprint("own-", i), "StatefulSet"
		}
		objs[2] = &appsv1.StatefulSet{ObjectMeta: ds.ObjectMeta, Spec: appsv1.StatefulSetSpec{Replicas: &two}, Status: appsv1.StatefulSetStatus{Replicas: 2, ReadyReplicas: 1}}
	}
	return objs
}

// Its ready pod is evicted again and again, so it is no sign that all is well on node-b.
func TestADeadNodeDoesNotHideALoopOfTheOtherPods(t *testing.T) {
	for _, kind := range []string{"deployment", "statefulset", "daemonset"} {
		for name, c := range map[string]struct {
			message, others string
			own             bool
		}{
			"its own limit":       {ownLimit, "0 of 1 healthy", true},
			"evicted by the node": {fmt.Sprintf(memoryLow, "20Mi", "0"), "0 of 2 healthy", false},
		} {
			t.Run(kind+" "+name, func(t *testing.T) {
				objs, ws := downNode()
				k := cluster(append(append(objs, copyOn("node-b", healthy("fine"))), halfDown(kind, c.message)...), ws...)
				r, text := scanOf(t, k, nil)
				if also := kind + "/prod/own also keeps failing by its own limit"; strings.Count(text, also) != map[bool]int{true: 1}[c.own] {
					t.Errorf("the loop:\n%s", text)
				}
				if len(r.Items) != 3 || len(r.Groups) != 1 || !strings.Contains(text, c.others) {
					t.Errorf("the healthy pods:\n%s", text)
				}
				res := investigateTarget(t, k, model.ResourceRef{Kind: kind, Namespace: "prod", Name: "own"})
				if top := topHypothesis(res); top == nil || top.Category != model.CatNodeDown || strings.Contains(res.Incident.Note, "also keeps failing by its own limit") != c.own {
					t.Errorf("top %+v, note %q", top, res.Incident.Note)
				}
			})
		}
	}
}

// Nobody wants another pod, so there is no next one that can fail.
func TestALoopThatNobodyWantsAnyMore(t *testing.T) {
	deployment := func(n int32) []runtime.Object {
		objs := loses(n, evictedAt(ownLimit, every(time.Minute, time.Minute, 6)...)...)
		objs[0].(*appsv1.Deployment).Spec.Replicas = &n
		if n == 0 {
			objs[0].(*appsv1.Deployment).Status = appsv1.DeploymentStatus{}
			objs = append(objs[:2], objs[3:]...)
		}
		return objs
	}
	set := func(n int32) []runtime.Object {
		objs := setLosing("own", "node-b", ownLimit)
		s := objs[1].(*appsv1.StatefulSet)
		s.Spec.Replicas, s.Status = &n, appsv1.StatefulSetStatus{Replicas: n, ReadyReplicas: n}
		if n == 0 {
			// The last failed pod is still there.
			p := objs[0].(*corev1.Pod)
			p.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: ownLimit, StartTime: &p.CreationTimestamp}
		}
		return objs
	}
	for name, c := range map[string]struct {
		objs  []runtime.Object
		kind  string
		quiet bool
	}{
		"deployment at 0":  {deployment(0), "deployment", true},
		"deployment at 1":  {deployment(1), "deployment", false},
		"statefulset at 0": {set(0), "statefulset", true},
		"statefulset at 1": {set(1), "statefulset", false},
	} {
		t.Run(name, func(t *testing.T) {
			r, text := scanOf(t, cluster(append(c.objs, goodNode("node-b", nil))), nil)
			if (len(r.Items) == 0) != c.quiet || strings.Contains(text, "the next pod can fail") == c.quiet {
				t.Errorf("%s", text)
			}
			res := diagnoseMany(t, c.objs, c.kind)
			top := topHypothesis(res)
			if (top == nil) != c.quiet || strings.Contains(res.Incident.Note, c.kind+"/prod/own has 0 replicas") != c.quiet {
				t.Errorf("top %+v, note %q", top, res.Incident.Note)
			}
		})
	}
}

// The owner of the failed pods is deleted or suspended.
func TestFailedPodsWithoutAnOwnerThatWorks(t *testing.T) {
	deployment := func(live bool) []runtime.Object {
		objs := loses(1, evictedAt(ownLimit, every(time.Minute, time.Minute, 6)...)...)
		if live {
			return objs[2:]
		}
		return objs[3:]
	}
	job := func(suspend bool) []runtime.Object {
		objs := loses(1, evictedAt(ownLimit, every(time.Minute, time.Minute, 6)...)...)
		var out []runtime.Object
		for _, o := range objs {
			p, ok := o.(*corev1.Pod)
			if !ok || p.Status.Phase != corev1.PodFailed {
				continue
			}
			p.OwnerReferences = []metav1.OwnerReference{{Kind: "Job", Name: "own", UID: "j", Controller: ptr(true)}}
			out = append(out, p)
		}
		return append(out, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "own", Namespace: "prod", UID: "j", CreationTimestamp: ago(time.Hour)},
			Spec: batchv1.JobSpec{Suspend: &suspend, BackoffLimit: ptr(int32(100))}, Status: batchv1.JobStatus{Failed: 6}})
	}
	for name, c := range map[string]struct {
		objs  []runtime.Object
		quiet bool
	}{
		"deployment and replica set deleted": {deployment(false), true},
		"a live pod says that it is there":   {deployment(true), false},
		"job suspended":                      {job(true), true},
		"job goes on":                        {job(false), false},
	} {
		t.Run(name, func(t *testing.T) {
			if r, text := scanOf(t, cluster(c.objs), nil); (len(r.Items) == 0) != c.quiet {
				t.Errorf("%s", text)
			}
		})
	}
	for suspend, want := range map[bool]bool{true: true, false: false} {
		res := investigateTarget(t, answerLogs(fake.NewSimpleClientset(job(suspend)...)), model.ResourceRef{Kind: "job", Namespace: "prod", Name: "own"})
		top := topHypothesis(res)
		if suspended := strings.Contains(fmt.Sprint(top, res.Incident.Note), "suspended"); suspended != want || strings.Contains(fmt.Sprint(top), "next pod") {
			t.Errorf("suspend %v: top %+v, note %q", suspend, top, res.Incident.Note)
		}
	}
}

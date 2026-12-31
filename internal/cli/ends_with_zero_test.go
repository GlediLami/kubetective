package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/model"
)

// endingWell lets the failed pods end with 0, so their phase is Succeeded. Only events have
// the text of the kubelet then, when there are any.
func endingWell(objs []runtime.Object, events bool) []runtime.Object {
	out := objs
	for _, o := range objs {
		p, ok := o.(*corev1.Pod)
		if !ok || p.Status.Phase != corev1.PodFailed {
			continue
		}
		end := p.Status.ContainerStatuses[0].State.Terminated
		if events {
			out = append(out, &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: p.Name + ".evicted", Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: p.Name},
				Reason: "Evicted", Message: p.Status.Message, Type: "Warning", Count: 1, FirstTimestamp: end.FinishedAt, LastTimestamp: end.FinishedAt})
		}
		p.Status.Phase, p.Status.Reason, p.Status.Message = corev1.PodSucceeded, "", ""
		end.ExitCode, end.Reason = 0, "Completed"
	}
	return out
}

// A program that ends with 0 at each eviction is evicted all the same.
func TestALoopOfPodsThatEndWithZero(t *testing.T) {
	small := fmt.Sprintf(memoryLow, "20Mi", "0")
	for name, c := range map[string]struct {
		message string
		n       int
		events  bool
		cat     model.HypothesisCategory // empty when it is healthy
	}{
		"its own limit":       {ownLimit, 5, true, model.CatStorage},
		"many of them":        {ownLimit, 60, true, model.CatStorage},
		"evicted by the node": {small, 5, true, model.CatNode},
		"one eviction":        {ownLimit, 1, true, ""},
		"two evictions":       {ownLimit, 2, true, ""},
		"nobody evicted them": {ownLimit, 5, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			objs := endingWell(loses(1, evictedAt(c.message, every(20*time.Second, time.Minute, c.n)...)...), c.events)
			res := diagnoseMany(t, objs, "deployment")
			k := cluster(objs)
			r, text := scanOf(t, k, nil)
			top := topHypothesis(res)
			if c.cat == "" {
				if top != nil || res.Incident.Severity != model.SevInfo || len(r.Items) != 0 {
					t.Errorf("top %+v\n%s", top, text)
				}
				return
			}
			says := fmt.Sprintf("%d pods of deployment/prod/own failed like this in the last 30 minutes, the last one 1 minute ago", c.n)
			wantClaim(t, res, c.cat, says)
			if res.Incident.Status != "EVICTED" || len(r.Items) != 1 || !strings.Contains(r.Items[0].Cause, says) || r.Items[0].Category != c.cat {
				t.Errorf("%s\n%s", res.Incident.Status, text)
			}
			for _, o := range res.Observations {
				if o.Kind == "pod.state" && o.Payload["phase"] == "Failed" && o.Payload["api_phase"] != "Succeeded" {
					t.Errorf("the phase of the API is lost: %v", o.Payload)
				}
			}
		})
	}
}

// Many of them cost no more requests than a few.
func TestManyPodsThatEndWithZeroAreFast(t *testing.T) {
	last := 0
	for _, n := range []int{5, 84} {
		c := cluster(append(endingWell(loses(1, evictedAt(ownLimit, every(10*time.Second, time.Minute, n)...)...), true), goodNode("node-a", nil)))
		withLogs(t, c, "own")
		if got := requests(c)[""]; got > 60 || last > 0 && got > last {
			t.Errorf("%d pods take %d requests", n, got)
		} else {
			last = got
		}
	}
}

// The API can keep the reason too. Then no event is needed, and they last for an hour only.
func TestZeroWithAReason(t *testing.T) {
	objs := loses(1, evictedAt(ownLimit, every(time.Minute, time.Minute, 4)...)...)
	for _, o := range objs {
		if p, ok := o.(*corev1.Pod); ok && p.Status.Phase == corev1.PodFailed {
			p.Status.Phase = corev1.PodSucceeded
		}
	}
	wantClaim(t, diagnoseMany(t, objs, "deployment"), model.CatStorage, "4 pods of deployment/prod/own")
	if r, text := scanOf(t, cluster(objs), nil); len(r.Items) != 1 {
		t.Errorf("%s", text)
	}
}

// The work of a Job is done when its pod ends with 0, whatever ended the pod.
func TestAJobPodThatEndsWithZeroAtItsEviction(t *testing.T) {
	objs := finishedJob()
	p := objs[1].(*corev1.Pod)
	p.Status.Message = ownLimit
	objs = endingWell(objs, true)
	objs[0].(*batchv1.Job).Status = batchv1.JobStatus{Succeeded: 1, Active: 1}
	if r, text := scanOf(t, cluster(objs), nil); len(r.Items) != 0 {
		t.Errorf("%s", text)
	}
	if res := investigateTarget(t, cluster(objs), model.ResourceRef{Kind: "job", Namespace: "prod", Name: "reindex"}); strings.Contains(fmt.Sprint(res.Observations), "api_phase") {
		t.Error("a pod of a Job counts as failed")
	}
}

// Without the events nobody can tell, and the answer says so.
func TestZeroWithoutTheRightToReadEvents(t *testing.T) {
	c := cluster(endingWell(loses(1, evictedAt(ownLimit, every(time.Minute, time.Minute, 4)...)...), true))
	c.PrependReactor("list", "events", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", nil)
	})
	r, text := scanOf(t, c, nil)
	if len(r.Items) != 0 || !strings.Contains(text, "events") {
		t.Errorf("%s", text)
	}
	if gaps := fmt.Sprint(withLogs(t, c, "own").EvidenceGaps); !strings.Contains(gaps, "events") {
		t.Errorf("gaps %s", gaps)
	}
}

// daemonLosing is a DaemonSet that loses its pod on node-a again and again. A good pod of
// it is on node-b.
func daemonLosing(message string) []runtime.Object {
	set := setLosing("own", "node-a", message)
	up := set[0].(*corev1.Pod)
	up.Name, up.OwnerReferences[0].Kind = "own-abcde", "DaemonSet"
	other := up.DeepCopy()
	other.Name, other.Spec.NodeName, other.CreationTimestamp = "own-bcdef", "node-b", ago(20*time.Hour)
	other.Status.StartTime = &other.CreationTimestamp
	objs := []runtime.Object{up, other, &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "own", Namespace: "prod", UID: "s", CreationTimestamp: ago(24 * time.Hour)}, Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 2, CurrentNumberScheduled: 2, UpdatedNumberScheduled: 2, NumberReady: 2, NumberAvailable: 2}}}
	for i := range 6 {
		e := set[2].(*corev1.Event).DeepCopy()
		e.Name, e.InvolvedObject.Name, e.Count = fmt.Sprint("e", i), fmt.Sprintf("own-xyz%02d", i), 1
		e.FirstTimestamp = ago(time.Duration(i+1) * 2 * time.Minute)
		e.LastTimestamp = e.FirstTimestamp
		objs = append(objs, e)
	}
	return objs
}

func TestADaemonSetThatLosesItsPods(t *testing.T) {
	for name, c := range map[string]struct {
		message string
		own     bool
	}{"its own limit": {ownLimit, true}, "evicted by the node": {fmt.Sprintf(memoryLow, "20Mi", "0"), false}} {
		t.Run(name, func(t *testing.T) {
			objs, ws := downNode()
			objs[0] = goodNode("node-a", underPressure)
			k := cluster(append(objs, daemonLosing(c.message)...), ws...)
			if r, text := scanOf(t, k, nil); len(r.Items) != 3 || len(r.Groups) != 1 || (len(r.Groups[0].Workloads) == 2) != c.own {
				t.Errorf("%s", text)
			}
			g, text := alertsWith(t, k, podAlert("api"), podAlert("web"), `{"status":"firing","labels":{"alertname":"KubeDaemonSetRolloutStuck","namespace":"prod","daemonset":"own"}}`)
			if len(g.Causes) != 1 || len(g.NotExplained) != 1 && c.own || c.own != strings.Contains(text, "Storage limit exceeded") {
				t.Errorf("%s", text)
			}
			objs = daemonLosing(c.message)
			bad := objs[0].(*corev1.Pod)
			bad.Status, bad.CreationTimestamp = crashing("own").status, ago(10*time.Minute)
			n := nodeCluster(append(objs, goodNode("node-a", nil), goodNode("node-b", nil), copyOn("node-b", healthy("api"))), crashing("api"))
			top := topHypothesis(diagnoseNodeOn(t, "node-a", n))
			if (top != nil && strings.Contains(top.Claim, "fail only on node node-a")) == c.own {
				t.Errorf("top = %+v", top)
			}
		})
	}
}

// The node report counts the pods that ended with 0 too.
func TestNodeReportKnowsPodsThatEndWithZero(t *testing.T) {
	for events, blamed := range map[bool]bool{true: false, false: true} {
		objs := endingWell(loses(1, evictedAt(ownLimit, every(2*time.Minute, time.Minute, 4)...)...), events)
		bad := objs[2].(*corev1.Pod).DeepCopy()
		objs[2].(*corev1.Pod).Spec.NodeName = "node-b"
		bad.Name, bad.Status, bad.CreationTimestamp, bad.Spec.NodeName = "own-abc12-bad", crashing("own").status, ago(10*time.Minute), "node-a"
		k := nodeCluster(append(objs, bad, goodNode("node-a", nil), goodNode("node-b", nil), copyOn("node-b", healthy("api"))), crashing("api"))
		top := topHypothesis(diagnoseNodeOn(t, "node-a", k))
		if (top != nil && strings.Contains(top.Claim, "fail only on node node-a")) != blamed {
			t.Errorf("events %v: top = %+v", events, top)
		}
	}
}

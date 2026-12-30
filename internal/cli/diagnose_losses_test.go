package cli

import (
	"context"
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
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

const memoryLow = "The node was low on resource: memory. Threshold quantity: 100Mi, available: 60Mi. Container app was using %s, request is %s, has larger consumption of memory. "

// Pods that the node evicted are a loop too, whoever ended them.
func TestAWorkloadThatIsEvictedByItsNodeAgainAndAgain(t *testing.T) {
	gaps := every(6*time.Minute, 2*time.Minute, 5)
	for name, c := range map[string]struct {
		pods []lost
		cat  model.HypothesisCategory
		side model.Side
		want []string
	}{
		"it eats the memory":  {evictedAt(fmt.Sprintf(memoryLow, "14Gi", "0"), gaps...), model.CatNode, model.SideWorkload, []string{`The kubelet says: "Container app was using 14Gi, request is 0, has larger consumption of memory"`, "5 pods of deployment/prod/own failed like this"}},
		"a small one":         {evictedAt(fmt.Sprintf(memoryLow, "20Mi", "0"), gaps...), model.CatNode, model.SideUnclear, []string{"Node ran out of memory", "5 pods"}},
		"close to its asking": {evictedAt(fmt.Sprintf(memoryLow, "1050Mi", "1Gi"), gaps...), model.CatNode, model.SideUnclear, []string{"Node ran out of memory", "5 pods"}},
		"without text":        {evictedAt("", gaps...), model.CatStorage, model.SideUnclear, []string{"The kubelet evicted the pod", "5 pods"}},
		"mostly its own":      {append(evictedAt(ownLimit, time.Minute, 2*time.Minute), evictedAt(nodeLow, 3*time.Minute)...), model.CatStorage, model.SideWorkload, []string{"Storage limit exceeded", "3 pods"}},
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnose(t, fake.NewSimpleClientset(loses(1, c.pods...)...), "deployment", "own")
			top := topHypothesis(res)
			for _, w := range c.want {
				if top == nil || top.Category != c.cat || !strings.Contains(top.Claim, w) {
					t.Errorf("no %q in %+v", w, top)
				}
			}
			if res.Who == nil || res.Who.Side != c.side || res.Incident.Severity != model.SevHigh {
				t.Errorf("%s, who %+v", res.Incident.Severity, res.Who)
			}
			r, text := scanText(t, loses(1, c.pods...))
			if len(r.Items) != 1 || strings.Count(text, "failed like this") != 1 {
				t.Errorf("scan:\n%s", text)
			}
			t.Log(text)
		})
	}
}

// waves are replicas that fail together. Each one is created when one of the wave before
// failed, and those of the first wave ran for a day.
func waves(message string, replicas int, ago ...time.Duration) (out []lost) {
	for w := range ago {
		for i := range replicas {
			at := ago[w] + time.Duration(i)*time.Second
			born := at + 24*time.Hour
			if w+1 < len(ago) {
				born = ago[w+1] + time.Duration(i)*time.Second
			}
			out = append(out, lost{at, "Evicted", message, func(p *corev1.Pod) { p.CreationTimestamp = metav1.NewTime(time.Now().Add(-born)) }})
		}
	}
	return out
}

// A node under pressure evicts all replicas that it has. When the next ones work, that is over.
func TestReplicasThatAreEvictedTogether(t *testing.T) {
	hourly := every(time.Hour, 2*time.Minute, 6)
	for name, c := range map[string]struct {
		pods []lost
		want model.Severity // INFO when it is over
	}{
		"3 at once":                     {waves(nodeLow, 3, 2*time.Minute), model.SevInfo},
		"10 at once":                    {waves(nodeLow, 10, 2*time.Minute), model.SevInfo},
		"the next node was full too":    {waves(nodeLow, 3, 2*time.Minute, 5*time.Minute), model.SevInfo},
		"two waves an hour apart":       {waves(nodeLow, 10, 2*time.Minute, 62*time.Minute), model.SevInfo},
		"two waves, four hours apart":   {waves(nodeLow, 10, 2*time.Minute, 4*time.Hour), model.SevInfo},
		"own limit, 1 replica":          {waves(ownLimit, 1, time.Minute, 2*time.Minute, 3*time.Minute), model.SevHigh},
		"own limit, 3 replicas":         {waves(ownLimit, 3, time.Minute, 2*time.Minute, 3*time.Minute), model.SevHigh},
		"a wave every hour, five hours": {waves(nodeLow, 3, hourly...), model.SevWarning},
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnose(t, fake.NewSimpleClientset(loses(1, c.pods...)...), "deployment", "own")
			r, text := scanText(t, loses(1, c.pods...))
			if res.Incident.Severity != c.want {
				t.Errorf("%+v", res.Incident)
			}
			if c.want == model.SevInfo {
				if topHypothesis(res) != nil || !strings.Contains(res.Incident.Note, "all replicas are ready without it") || len(r.Items) != 0 {
					t.Errorf("%+v\n%s", res.Incident, text)
				}
			} else if len(r.Items) != 1 || r.Items[0].Severity != c.want {
				t.Errorf("scan:\n%s", text)
			}
		})
	}
}

func TestAWorkloadThatLosesAPodNowAndThen(t *testing.T) {
	pods := evictedAt(ownLimit, every(16*time.Minute, 2*time.Minute, 90)...)
	res := diagnose(t, fake.NewSimpleClientset(loses(1, pods...)...), "deployment", "own")
	wantTop(t, res, model.CatStorage, "90 pods of deployment/prod/own failed like this in the last 23 hours")
	if res.Incident.Severity != model.SevWarning {
		t.Errorf("severity %s", res.Incident.Severity)
	}
	if r, text := scanText(t, loses(1, pods...)); len(r.Items) != 1 || r.Items[0].Severity != model.SevWarning {
		t.Errorf("scan:\n%s", text)
	}
}

// evictedSet is a StatefulSet that is ready. Its controller deleted the failed pods.
func evictedSet(n int32, message string) []runtime.Object {
	one := int32(1)
	p := healthy("db").objects()[2].(*corev1.Pod)
	p.Name, p.CreationTimestamp = "db-0", ago(70*time.Second)
	p.OwnerReferences = []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", UID: "s", Controller: ptr(true)}}
	p.Status.StartTime = &p.CreationTimestamp
	p.Status.ContainerStatuses[0].State = running(true, time.Minute)
	ev := func(kind, name, reason, msg string) *corev1.Event {
		return &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: name + "." + strings.ToLower(reason), Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: kind, Namespace: "prod", Name: name},
			Reason: reason, Message: msg, Type: "Warning", Count: n, FirstTimestamp: ago(29 * time.Minute), LastTimestamp: ago(75 * time.Second)}
	}
	objs := []runtime.Object{p, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", UID: "s", CreationTimestamp: ago(24 * time.Hour)}, Spec: appsv1.StatefulSetSpec{Replicas: &one}, Status: appsv1.StatefulSetStatus{Replicas: 1, ReadyReplicas: 1}},
		ev("StatefulSet", "db", "RecreatingFailedPod", "StatefulSet prod/db is recreating failed Pod db-0")}
	if message != "" {
		objs = append(objs, ev("Pod", "db-0", "Evicted", message))
	}
	return objs
}

func TestAStatefulSetWhoseFailedPodsAreGone(t *testing.T) {
	res := diagnose(t, fake.NewSimpleClientset(evictedSet(20, emptyDir)...), "statefulset", "db")
	wantTop(t, res, model.CatStorage, `to emptyDir volume "tmp" and was evicted. 20 pods of statefulset/prod/db failed like this`)
	wantWho(t, res.Who, model.SideWorkload, "")
	r, text := scanText(t, evictedSet(20, emptyDir))
	if len(r.Items) != 1 || r.Items[0].Severity != model.SevHigh || strings.Count(text, "failed like this") != 1 {
		t.Errorf("scan:\n%s", text)
	}
	t.Log(text)

	res = diagnose(t, fake.NewSimpleClientset(evictedSet(20, "")...), "statefulset", "db")
	if res.Incident.Status != model.StatusUnknown || !strings.Contains(fmt.Sprint(res.Incident), "20 pods of statefulset/prod/db failed") {
		t.Errorf("without the reason: %+v", res.Incident)
	}
	_, text = scanText(t, evictedSet(20, ""))
	t.Log(text)

	res = diagnose(t, fake.NewSimpleClientset(evictedSet(2, emptyDir)...), "statefulset", "db")
	if len(res.Hypotheses) > 0 || len(res.Incident.Unexplained) > 0 {
		t.Errorf("two evictions: %+v", res.Incident)
	}
}

func triesOf(limit int32, st batchv1.JobStatus, fails ...time.Duration) []runtime.Object {
	objs := []runtime.Object{&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "import", Namespace: "prod", UID: "j", CreationTimestamp: ago(5 * time.Hour)}, Spec: batchv1.JobSpec{BackoffLimit: &limit}, Status: st}}
	for i, d := range fails {
		objs = append(objs, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("import-x%02d", i), Namespace: "prod", CreationTimestamp: ago(d + time.Minute), Labels: map[string]string{"job-name": "import"}, OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "import", UID: "j", Controller: ptr(true)}}},
			Spec:   corev1.PodSpec{NodeName: "node-a", Containers: []corev1.Container{{Name: "app", Image: "i:1"}}},
			Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(d)}}}}}})
	}
	return objs
}

func TestAJobWithManyTries(t *testing.T) {
	logs := map[string]string{"prod/app": "FATAL table orders does not exist"}
	for name, c := range map[string]struct {
		objs  []runtime.Object
		fault bool
	}{
		"45 failed":              {triesOf(100, batchv1.JobStatus{Failed: 45}, every(6*time.Minute, time.Minute, 45)...), true},
		"one, 12 minutes ago":    {triesOf(100, batchv1.JobStatus{Failed: 1}, 12*time.Minute), true},
		"two failed":             {triesOf(100, batchv1.JobStatus{Failed: 2}, time.Minute, 3*time.Minute), false},
		"it worked on the third": {triesOf(100, batchv1.JobStatus{Failed: 2, Succeeded: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}}}, time.Minute, 30*time.Minute), false},
	} {
		t.Run(name, func(t *testing.T) {
			res := said(t, c.objs, logs, "job", "import")
			if c.fault != (topHypothesis(res) != nil) || c.fault && res.Incident.Severity != model.SevHigh {
				t.Errorf("%+v, %+v", res.Incident, topHypothesis(res))
			}
			if c.fault {
				t.Log(topHypothesis(res).Claim)
			}
		})
	}
}

// Too early to say is no answer when the events that could tell were refused.
func TestStartingWithoutTheRightToReadEvents(t *testing.T) {
	w := healthy("api")
	w.age = 9 * time.Minute
	w.status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting("ContainerCreating", "")}}}
	objs := w.objects()
	objs[0].(*appsv1.Deployment).Status = appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Status: "True", Reason: "ReplicaSetUpdated", LastUpdateTime: ago(9 * time.Minute)}}}
	c := fake.NewSimpleClientset(objs...)
	c.PrependReactor("list", "events", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "events"}, "", nil)
	})
	req := &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}, Window: api.Since(30 * time.Minute)}
	res, err := newEngine(k8scollect.New(answerLogs(c))).Investigate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Incident.Status != analyze.StatusStarting || !strings.Contains(fmt.Sprint(res.EvidenceGaps), "events") {
		t.Errorf("%s %s, gaps %v", res.Incident.Status, res.Incident.Note, res.EvidenceGaps)
	}
}

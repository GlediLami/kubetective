package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/scan"
)

func restartedTimes(n int32, reason string, code int32, up time.Duration, ready bool) workload {
	w := healthy("once")
	w.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", Ready: ready, RestartCount: n, State: running(ready, up),
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: reason, ExitCode: code, FinishedAt: ago(up + time.Second)}}}
	return w
}

// onceCluster has the replica count that a real Deployment has.
func onceCluster(w workload) *fake.Clientset {
	objs := w.objects()
	one := int32(1)
	d := objs[0].(*appsv1.Deployment)
	d.Spec.Replicas, d.Status.Replicas, d.Status.ReadyReplicas, d.Status.AvailableReplicas = &one, 1, 1, 1
	return answerLogs(fake.NewSimpleClientset(objs...))
}

// Seen on a real cluster: one crash minutes ago, and the report said "Something is
// broken" while the pod was ready.
func TestRestartedOnceIsNotBroken(t *testing.T) {
	once := func() workload { return restartedTimes(1, "Error", 1, 4*time.Minute, true) }
	res := diagnose(t, cluster(nil, once()), "deployment", "once")
	if len(res.Incident.Unexplained) > 0 || res.Incident.Severity != model.SevInfo || !strings.Contains(res.Incident.Note, "restarted once, 4 minutes ago (Error, exit code 1). It runs and is ready since then") {
		t.Errorf("got %+v", res.Incident)
	}

	// With a known cause, the cause stays, and the severity says that it is over.
	oom := diagnose(t, cluster(nil, restartedTimes(1, "OOMKilled", 137, 4*time.Minute, true)), "deployment", "once")
	if oom.Incident.Status != "OOMKILLED" || oom.Incident.Severity != model.SevWarning || !strings.Contains(oom.Incident.Note, "ready since then") {
		t.Errorf("got %+v", oom.Incident)
	}

	c := onceCluster(once())
	c.PrependReactor("get", "pods/log", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &runtime.Unknown{Raw: []byte("ERROR: first start")}, nil
	})
	r, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	r.Text(&b)
	if len(r.Items) != 0 || r.WorthPosting() || !strings.Contains(b.String(), "nothing is broken") || !strings.Contains(b.String(), `Before that it logged: "ERROR: first start"`) {
		t.Errorf("got %s", b.String())
	}
	b.Reset()
	r.WithoutLogs().Text(&b)
	if strings.Contains(b.String(), "first start") || !strings.Contains(b.String(), "ready since then") {
		t.Errorf("a log line gets to the chat: %s", b.String())
	}
}

// The container is fine again, and the service that it needs is still down.
func TestRestartedOnceWithACauseThatIsStillThere(t *testing.T) {
	w := restartedTimes(1, "Error", 1, 4*time.Minute, true)
	w.spec.Containers[0].Env = []corev1.EnvVar{{Name: "QUEUE_HOST", Value: "queue"}}
	c := onceCluster(w)
	for _, o := range []runtime.Object{
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "queue", Namespace: "prod"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "queue"}}},
		&corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "queue", Namespace: "prod"}},
	} {
		if err := c.Tracker().Add(o); err != nil {
			t.Fatal(err)
		}
	}
	c.PrependReactor("get", "pods/log", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &runtime.Unknown{Raw: []byte("error: queue connection lost")}, nil
	})
	r, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Restarted) > 0 || len(r.Items) != 1 {
		t.Fatalf("%+v, %+v", r.Items, r.Restarted)
	}
	if it := r.Items[0]; it.Category != model.CatUpstream || it.Severity != model.SevWarning || it.Pods != 0 || !strings.Contains(it.Cause, "ready since then") {
		t.Errorf("%+v", it)
	}
}

func TestRestartsThatAreStillAProblem(t *testing.T) {
	for name, w := range map[string]workload{
		"again and again": restartedTimes(4, "Error", 1, 4*time.Minute, false),
		"twice, just now": restartedTimes(2, "Error", 1, 10*time.Second, true),
		"just now":        restartedTimes(1, "Error", 1, 10*time.Second, true),
		"not ready since": restartedTimes(1, "Error", 1, 4*time.Minute, false),
	} {
		c := onceCluster(w)
		r, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Now: testNow})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Items) != 1 || r.Items[0].Severity != model.SevHigh || r.Items[0].Pods != 1 || len(r.Restarted) > 0 {
			t.Errorf("%s: %+v, %+v", name, r.Items, r.Restarted)
		}
		if res := diagnose(t, cluster(nil, w), "deployment", "once"); res.Incident.Severity == model.SevInfo {
			t.Errorf("%s: %+v", name, res.Incident)
		}
	}
}

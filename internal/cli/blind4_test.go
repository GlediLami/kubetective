package cli

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
)

// The situations of the second blind test for 1.7 (hack/live/blind/fourth), each with
// another case of the same kind and one where the rule must stay silent.

const startupRefused = `Startup probe failed: Get "http://10.0.0.1:8080/healthz": dial tcp 10.0.0.1:8080: connect: connection refused`

// slowStarter runs for up and has a startup probe of 15 minutes.
func slowStarter(up time.Duration) workload {
	w := notReady("search", nil)
	w.age = up + time.Second
	w.spec.Containers[0].StartupProbe = &corev1.Probe{PeriodSeconds: 10, FailureThreshold: 90}
	w.status.ContainerStatuses[0].State = running(false, up)
	return w
}

// rolling sets a Deployment with an older pod that still serves.
func rolling(objs []runtime.Object, updatedAgo time.Duration) []runtime.Object {
	d := objs[0].(*appsv1.Deployment)
	two := int32(1)
	d.Spec.Replicas = &two
	d.Status = appsv1.DeploymentStatus{Replicas: 2, UpdatedReplicas: 1, AvailableReplicas: 1, Conditions: []appsv1.DeploymentCondition{
		{Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "ReplicaSetUpdated", LastUpdateTime: ago(updatedAgo)}}}
	return objs
}

func TestPodWithinItsStartupProbeIsStarting(t *testing.T) {
	same := func(*corev1.Pod) {}
	delayed := notReady("search", nil)
	delayed.status.ContainerStatuses[0].State = running(false, 2*time.Minute)
	delayed.spec.Containers[0].ReadinessProbe = &corev1.Probe{InitialDelaySeconds: 300}
	pulling := notReady("search", nil)
	pulling.age = 4 * time.Minute
	pulling.status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting("ContainerCreating", "")}}}
	killed := slowStarter(20 * time.Second)
	killed.age, killed.status.ContainerStatuses[0].RestartCount = 16*time.Minute, 1
	broken := slowStarter(20 * time.Second)
	broken.status.ContainerStatuses[0].State = waiting("ImagePullBackOff", "Back-off pulling image")
	refused := event("search-abc12-x1", "Unhealthy", startupRefused, 4)
	for name, c := range map[string]struct {
		objs  []runtime.Object
		start bool
		note  string
	}{
		"13: it loads its index":    {append(rolling(adds(slowStarter(14*time.Second), same), 14*time.Second), refused), true, "Its startup probe gives it 14 minutes more. Until then 1 pod(s) of the old version serve"},
		"minutes later":             {append(adds(slowStarter(10*time.Minute), same), refused), true, "Its startup probe gives it 4 minutes more"},
		"before its first probe":    {adds(delayed, same), true, "Its first readiness probe comes in 2 minutes"},
		"a rollout pulls an image":  {rolling(adds(pulling, same), 4*time.Minute), true, "The progress deadline of its rollout is in 5 minutes"},
		"the time is over":          {append(adds(slowStarter(16*time.Minute), same), refused), false, ""},
		"the kubelet killed it":     {append(adds(killed, same), refused), false, ""},
		"another fault":             {adds(broken, same), false, ""},
		"the rollout has no time":   {rolling(adds(pulling, same), 11*time.Minute), false, ""},
		"no rollout says so either": {adds(pulling, same), false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			res := said(t, c.objs, map[string]string{"prod/app": "loading index 3 of 40"}, "deployment", "search")
			inc := res.Incident
			if !c.start {
				if inc.Status == "STARTING" || inc.Severity == model.SevInfo {
					t.Errorf("%s %s: %s", inc.Status, inc.Severity, inc.Note)
				}
				return
			}
			if inc.Status != "STARTING" || inc.Severity != model.SevInfo || res.Who != nil || len(res.Hypotheses) > 0 || len(res.Findings) > 0 || len(res.Recommendations) > 0 {
				t.Errorf("%s %s, who %+v, %+v", inc.Status, inc.Severity, res.Who, res.Hypotheses)
			}
			if !strings.Contains(inc.Note, c.note) {
				t.Errorf("note = %q", inc.Note)
			}
			r, text := scanOf(t, answerLogs(fake.NewSimpleClientset(c.objs...)), nil)
			if len(r.Items) != 0 || len(r.TooEarly) != 1 {
				t.Errorf("the scan:\n%s", text)
			}
		})
	}
}

// A startup probe is no advice for a container that has one.
func TestNoSecondStartupProbe(t *testing.T) {
	for with, want := range map[bool]string{true: "raise failureThreshold of its startup probe", false: "add a startup probe"} {
		w := slowStarter(16 * time.Minute)
		if !with {
			w.spec.Containers[0].StartupProbe = nil
		}
		res := said(t, append(adds(w, func(*corev1.Pod) {}), event("search-abc12-x1", "Unhealthy", strings.Replace(startupRefused, "Startup", "Liveness", 1), 90)), nil, "deployment", "search")
		if got := topAction(res); !strings.Contains(got, want) {
			t.Errorf("startup probe %v: %s", with, got)
		}
	}
}

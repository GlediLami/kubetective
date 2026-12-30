package scan

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func meta(name string, age time.Duration) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: ago(age)}
}

func job(name, cron string, age time.Duration, failed bool) *batchv1.Job {
	j := &batchv1.Job{ObjectMeta: meta(name, age)}
	if cron != "" {
		j.OwnerReferences = []metav1.OwnerReference{{Kind: "CronJob", Name: cron}}
	}
	if failed {
		j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "DeadlineExceeded", LastTransitionTime: ago(age)}}
	} else {
		j.Status.Succeeded = 1
	}
	return j
}

func scanObjects(t *testing.T, opt Options, objs ...runtime.Object) *Result {
	t.Helper()
	opt.Now, opt.Since = now, 30*time.Minute
	res, err := Run(context.Background(), fake.NewClientset(objs...), &verdicts{}, opt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestProblemsWithoutPods(t *testing.T) {
	blocked := &appsv1.Deployment{ObjectMeta: meta("api", time.Hour), Status: appsv1.DeploymentStatus{Replicas: 2,
		Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue}}}}
	zero := int32(0)
	deleted := ago(time.Hour)
	stuck := func(name string) *corev1.Pod {
		return pod(name, of("web"), func(p *corev1.Pod) { p.DeletionTimestamp, p.Finalizers = &deleted, []string{"x"} })
	}
	hpa := func(active corev1.ConditionStatus) *autoscalingv2.HorizontalPodAutoscaler {
		return &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: meta("api", time.Hour),
			Spec: autoscalingv2.HorizontalPodAutoscalerSpec{ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{Kind: "Deployment", Name: "api"}},
			Status: autoscalingv2.HorizontalPodAutoscalerStatus{Conditions: []autoscalingv2.HorizontalPodAutoscalerCondition{
				{Type: autoscalingv2.ScalingActive, Status: active, Reason: "FailedGetExternalMetric", LastTransitionTime: ago(time.Hour)}}}}
	}
	drained := func(cordoned bool) []runtime.Object {
		return []runtime.Object{
			&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Spec: corev1.NodeSpec{Unschedulable: cordoned}},
			pod("db-1", of("db"), func(p *corev1.Pod) { p.Spec.NodeName, p.Labels["app"] = "n1", "db" }),
			&policyv1.PodDisruptionBudget{ObjectMeta: meta("db", time.Hour), Spec: policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "db"}}},
				Status: policyv1.PodDisruptionBudgetStatus{ExpectedPods: 1, CurrentHealthy: 1, DesiredHealthy: 1}},
		}
	}
	for _, c := range []struct {
		name string
		objs []runtime.Object
		want string
	}{
		{"autoscaler without a metric", []runtime.Object{hpa(corev1.ConditionFalse)}, "deployment/prod/api 0/0 autoscaling does not work"},
		{"autoscaler that works", []runtime.Object{hpa(corev1.ConditionTrue)}, ""},
		{"drain blocked", drained(true), "deployment/prod/db 0/0 blocks the drain of node n1"},
		{"budget without a drain", drained(false), ""},
		{"quota", []runtime.Object{blocked}, "deployment/prod/api 0/0 pods cannot be created"},
		{"no pods", []runtime.Object{&appsv1.StatefulSet{ObjectMeta: meta("db", time.Hour)}}, "statefulset/prod/db 0/0 no pods"},
		{"just created", []runtime.Object{&appsv1.Deployment{ObjectMeta: meta("api", 10*time.Second)}}, ""},
		{"scaled to zero", []runtime.Object{&appsv1.Deployment{ObjectMeta: meta("api", time.Hour), Spec: appsv1.DeploymentSpec{Replicas: &zero}}}, ""},
		{"daemonset without matching nodes", []runtime.Object{&appsv1.DaemonSet{ObjectMeta: meta("agent", time.Hour)}}, ""},
		{"load balancer", []runtime.Object{&corev1.Service{ObjectMeta: meta("web", time.Hour), Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer}}}, "service/prod/web 0/0 no external address"},
		{"cluster ip", []runtime.Object{&corev1.Service{ObjectMeta: meta("web", time.Hour)}}, ""},
		{"job without its pods", []runtime.Object{job("migrate", "", 5*time.Minute, true)}, "job/prod/migrate 0/0 Job failed: DeadlineExceeded"},
		{"old job", []runtime.Object{job("migrate", "", 5*time.Hour, true)}, ""},
		{"cron job recovered", []runtime.Object{job("b-1", "b", 9*time.Minute, true), job("b-2", "b", 4*time.Minute, false)}, ""},
		{"cron job broke", []runtime.Object{job("b-1", "b", 9*time.Minute, false), job("b-2", "b", 4*time.Minute, true)}, "cronjob/prod/b 0/0 Job failed: DeadlineExceeded"},
		{"terminating pods", []runtime.Object{stuck("a"), stuck("b"), pod("c", of("web"))}, "deployment/prod/web 2/2 Terminating"},
		{"namespace", []runtime.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "old", DeletionTimestamp: &deleted, Finalizers: []string{"x"}}}}, "namespace/old 0/0 Terminating"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := summary(scanObjects(t, Options{}, c.objs...)); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
	var out bytes.Buffer
	scanObjects(t, Options{}, blocked).Text(&out)
	if s := out.String(); strings.Contains(s, "pods failing") || !strings.Contains(s, "kubetective investigate deployment/api -n prod") {
		t.Errorf("text = %s", s)
	}
}

// A missing permission must not read as good health.
func TestUncheckedKindsAreNamed(t *testing.T) {
	c := fake.NewClientset(pod("a"))
	c.PrependReactor("list", "jobs", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("forbidden") })
	res, err := Run(context.Background(), c, &verdicts{}, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	res.Text(&out)
	if !strings.Contains(out.String(), "could not be listed: jobs") {
		t.Errorf("text = %s", &out)
	}
}

func TestStateReportsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen.json")
	scan := func(at time.Time, limit int, pods ...runtime.Object) *Result {
		t.Helper()
		st, err := LoadState(path)
		if err != nil {
			t.Fatal(err)
		}
		res, err := Run(context.Background(), fake.NewClientset(pods...), &verdicts{}, Options{Now: at, State: st, Max: limit})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Save(path); err != nil {
			t.Fatal(err)
		}
		return res
	}
	a, b, c := pod("a", crashing), pod("b", crashing), pod("c", crashing)
	if r := scan(now, 1, a, b); len(r.Items) != 1 || r.Skipped != 1 {
		t.Fatalf("first: %+v", r)
	}
	// The one that was over the limit was never reported, so it comes now.
	if r := scan(now.Add(time.Minute), 0, a, b); summary(r) != "pod/prod/b 1/1 CrashLoopBackOff" || r.Known != 1 {
		t.Fatalf("second: %+v", r)
	}
	r := scan(now.Add(2*time.Minute), 0, a, b)
	var out bytes.Buffer
	r.Text(&out)
	if len(r.Items) != 0 || !strings.Contains(out.String(), "nothing new (2 known problem(s)") {
		t.Fatalf("third: %+v %s", r, &out)
	}
	if r := scan(now.Add(3*time.Minute), 0, a, b, c); len(r.Items) != 1 || r.Items[0].Target.Name != "c" {
		t.Fatalf("new one: %+v", r)
	}
	// A short recovery is not news. A long one is.
	scan(now.Add(4*time.Minute), 0, pod("a"))
	if r := scan(now.Add(20*time.Minute), 0, a); len(r.Items) != 0 {
		t.Errorf("flapping: %+v", r)
	}
	if r := scan(now.Add(3*time.Hour), 0, a); len(r.Items) != 1 {
		t.Errorf("came back after hours: %+v", r)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(path); err == nil {
		t.Error("a broken state file must be an error, not an empty state")
	}
}

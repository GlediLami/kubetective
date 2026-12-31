package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/engine"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/pkg/api"
)

// These tests build a small cluster per incident and run the shipped engine
// over it, collector included. The scenario suite replays recordings, so it
// cannot catch a collector that never records the decisive fact.

var testNow = time.Now().Add(-time.Second).Truncate(time.Second)

func ago(d time.Duration) metav1.Time { return metav1.Time{Time: testNow.Add(-d)} }

type workload struct {
	name   string
	age    time.Duration
	spec   corev1.PodSpec
	status corev1.PodStatus
}

// objects renders deployment -> replicaset -> pod plus a service.
func (w workload) objects() []runtime.Object {
	labels := map[string]string{"app": w.name, "pod-template-hash": "abc12"}
	created := ago(w.age)
	rs := w.name + "-abc12"
	if w.status.StartTime == nil {
		w.status.StartTime = &created
	}
	if w.spec.NodeName == "" {
		w.spec.NodeName = "node-a"
	}
	ready := w.status.Phase == corev1.PodRunning && len(w.status.ContainerStatuses) > 0 && w.status.ContainerStatuses[0].Ready
	addr := []corev1.EndpointAddress{{IP: "10.0.0.1"}}
	subset := corev1.EndpointSubset{NotReadyAddresses: addr}
	if ready {
		subset = corev1.EndpointSubset{Addresses: addr}
	}
	return []runtime.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: w.name, Namespace: "prod", UID: types.UID("d-" + w.name), CreationTimestamp: created}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: rs, Namespace: "prod", UID: types.UID("r-" + w.name), CreationTimestamp: created,
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: w.name, UID: types.UID("d-" + w.name)}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: rs + "-x1", Namespace: "prod", Labels: labels, CreationTimestamp: created,
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: rs, UID: types.UID("r-" + w.name)}}},
			Spec: w.spec, Status: w.status},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: w.name, Namespace: "prod", CreationTimestamp: created},
			Spec: corev1.ServiceSpec{Selector: map[string]string{"app": w.name}, Ports: []corev1.ServicePort{{Port: 8080}}}},
		&corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: w.name, Namespace: "prod"}, Subsets: []corev1.EndpointSubset{subset}},
	}
}

func event(pod, reason, msg string, count int32) *corev1.Event {
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: pod + "." + reason, Namespace: "prod"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: pod, Namespace: "prod"},
		Type:           "Warning", Reason: reason, Message: msg, Count: count, LastTimestamp: ago(time.Minute),
	}
}

func running(ready bool, d time.Duration) corev1.ContainerState {
	return corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: ago(d)}}
}

func waiting(reason, msg string) corev1.ContainerState {
	return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: msg}}
}

func healthy(name string) workload {
	return workload{name: name, age: time.Hour,
		spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:1"}}},
		status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{
			{Name: "app", Ready: true, State: running(true, time.Hour)}}}}
}

func brokenImage(name string) workload {
	return workload{name: name, age: 10 * time.Minute,
		spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "registry.invalid/" + name + ":v9"}}},
		status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{
			{Name: "app", State: waiting("ImagePullBackOff", "Back-off pulling image")}}}}
}

// notReady runs, and its readiness probe calls the given command.
func notReady(name string, probe []string, env ...corev1.EnvVar) workload {
	w := healthy(name)
	w.age = 10 * time.Minute
	w.spec.Containers[0].Env = env
	if probe != nil {
		w.spec.Containers[0].ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: probe}}}
	}
	w.status.ContainerStatuses[0].Ready = false
	w.status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
	return w
}

func cluster(extra []runtime.Object, ws ...workload) *fake.Clientset {
	objs := append([]runtime.Object{}, extra...)
	for _, w := range ws {
		objs = append(objs, w.objects()...)
	}
	return answerLogs(fake.NewSimpleClientset(objs...))
}

// answerLogs answers log requests like the fake client does by itself. Without
// it, the fake client first formats the request for an error that nobody sees.
// That reads a nil time and recovers, which can crash the test binary on some
// Windows machines (golang/go#81238).
func answerLogs(c *fake.Clientset) *fake.Clientset {
	c.PrependReactor("get", "pods/log", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &runtime.Unknown{Raw: []byte("fake logs")}, nil
	})
	return c
}

func diagnose(t *testing.T, c *fake.Clientset, kind, name string) *api.InvestigationResult {
	t.Helper()
	req := &api.InvestigationRequest{
		Target: model.ResourceRef{Kind: kind, Namespace: "prod", Name: name},
		Window: api.Since(30 * time.Minute),
	}
	res, err := newEngine(k8scollect.New(answerLogs(c))).Investigate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range res.EvidenceGaps {
		if g.Category == "unverified-port" { // a hint, not a failed collector
			continue
		}
		t.Fatalf("collector gap: %s", g.Description)
	}
	writeScenario(t, req, res)
	return res
}

// writeScenario saves the recording to KUBETECTIVE_WRITE_SCENARIO=<dir>, to seed a
// scenario.
func writeScenario(t *testing.T, req *api.InvestigationRequest, res *api.InvestigationResult) {
	t.Helper()
	if dir := os.Getenv("KUBETECTIVE_WRITE_SCENARIO"); dir != "" {
		inc := record.BuildIncident(engine.Version, req, res, "cluster-1")
		inc.ID, inc.Result = strings.ReplaceAll(filepath.Base(t.Name()), "/", "-"), nil
		if _, err := record.NewStore(dir).Save(inc); err != nil {
			t.Fatal(err)
		}
	}
}

func wantTop(t *testing.T, res *api.InvestigationResult, cat model.HypothesisCategory, claim string) {
	t.Helper()
	top := topHypothesis(res)
	if top == nil {
		t.Fatalf("no hypothesis, want %s (status %s)", cat, res.Incident.Status)
	}
	if top.Category != cat || !strings.Contains(top.Claim, claim) {
		t.Fatalf("top = %s %q, want %s containing %q", top.Category, top.Claim, cat, claim)
	}
	if top.Score.Score < 0.8 {
		t.Errorf("score = %.2f, want at least 0.80", top.Score.Score)
	}
}

func TestDiagnoseMissingSecretInEnv(t *testing.T) {
	w := healthy("pay")
	w.status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{
		{Name: "app", State: waiting("CreateContainerConfigError", `secret "stripe" not found`)}}}
	ev := event("pay-abc12-x1", "Failed", `Error: secret "stripe" not found`, 12)
	res := diagnose(t, cluster([]runtime.Object{ev}, w), "deployment", "pay")
	wantTop(t, res, model.CatMissingSecret, `Secret "stripe"`)
	if res.Incident.Status != "MISSINGCONFIG" {
		t.Errorf("status = %s", res.Incident.Status)
	}
}

func TestDiagnoseMissingConfigMapKey(t *testing.T) {
	w := healthy("pay")
	w.status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{
		{Name: "app", State: waiting("CreateContainerConfigError", `couldn't find key LOG_LEVEL in ConfigMap prod/pay-config`)}}}
	wantTop(t, diagnose(t, cluster(nil, w), "deployment", "pay"), model.CatMissingConfig, `key "LOG_LEVEL" in ConfigMap "pay-config"`)
}

// The Secret was created after a few failed mounts and the pod came up. The
// old event is still in the window.
func TestMissingSecretThatWasFixedIsSilent(t *testing.T) {
	ev := event("pay-abc12-x1", "FailedMount", `MountVolume.SetUp failed for volume "c" : secret "stripe" not found`, 3)
	res := diagnose(t, cluster([]runtime.Object{ev}, healthy("pay")), "deployment", "pay")
	if top := topHypothesis(res); top != nil {
		t.Errorf("claimed %q on a running pod", top.Claim)
	}
}

func blockedInit(d time.Duration, cmd ...string) workload {
	w := healthy("api")
	w.age = d + time.Second
	w.spec.InitContainers = []corev1.Container{{Name: "wait", Image: "busybox", Command: cmd}}
	w.status = corev1.PodStatus{Phase: corev1.PodPending,
		InitContainerStatuses: []corev1.ContainerStatus{{Name: "wait", State: running(false, d)}},
		ContainerStatuses:     []corev1.ContainerStatus{{Name: "app", State: waiting("PodInitializing", "")}}}
	return w
}

func TestDiagnoseBlockedInitContainer(t *testing.T) {
	res := diagnose(t, cluster(nil, blockedInit(9*time.Minute, "sh", "-c", "sleep 99999")), "deployment", "api")
	wantTop(t, res, model.CatInit, "init container wait has not finished")
	if res.Incident.Status != "INITBLOCKED" {
		t.Errorf("status = %s", res.Incident.Status)
	}
}

// When the init container waits for a service that is down, the service is the
// answer.
func TestDiagnoseInitContainerWaitingForDeadService(t *testing.T) {
	res := diagnose(t, cluster(nil, blockedInit(9*time.Minute, "sh", "-c", "until nc -z db 5432; do sleep 1; done"), brokenImage("db")), "deployment", "api")
	wantTop(t, res, model.CatUpstream, "service db has no ready endpoints (pod db-abc12-x1: ImagePullBackOff)")
}

func TestDiagnoseInitContainerWaitingForMissingService(t *testing.T) {
	res := diagnose(t, cluster(nil, blockedInit(9*time.Minute, "sh", "-c", "until nc -z db.prod.svc.cluster.local 5432; do sleep 1; done")), "deployment", "api")
	wantTop(t, res, model.CatUpstream, "service db does not exist")
}

func TestStartingPodsAreNotIncidents(t *testing.T) {
	fresh := healthy("web")
	fresh.age = 5 * time.Second
	fresh.status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{
		{Name: "app", State: waiting("ContainerCreating", "")}}}
	for name, w := range map[string]workload{"init just started": blockedInit(5 * time.Second), "container creating": fresh} {
		t.Run(name, func(t *testing.T) {
			objs := w.objects()[:3] // no service: its endpoints are empty for now
			res := diagnose(t, fake.NewSimpleClientset(objs...), "deployment", w.name)
			if top := topHypothesis(res); top != nil || res.Incident.Status == model.StatusUnknown {
				t.Errorf("status %s, top %+v, unexplained %v", res.Incident.Status, top, res.Incident.Unexplained)
			}
		})
	}
}

// Before 1.1 every init container was recorded as waiting, so a healthy pod
// with one read as broken.
func TestHealthyPodWithInitContainersIsSilent(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	w := healthy("web")
	w.spec.InitContainers = []corev1.Container{{Name: "migrate"}, {Name: "proxy", RestartPolicy: &always}}
	w.status.InitContainerStatuses = []corev1.ContainerStatus{
		{Name: "migrate", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", FinishedAt: ago(time.Hour)}}},
		{Name: "proxy", Ready: true, State: running(true, time.Hour)}}
	res := diagnose(t, cluster(nil, w), "deployment", "web")
	if len(res.Hypotheses) != 0 || len(res.Findings) != 0 || res.Incident.Status != "INVESTIGATED" {
		t.Errorf("status %s, findings %v, hypotheses %v", res.Incident.Status, res.Findings, res.Hypotheses)
	}
}

func TestCrashingInitContainerIsACrashLoop(t *testing.T) {
	w := blockedInit(9 * time.Minute)
	w.status.InitContainerStatuses[0] = corev1.ContainerStatus{Name: "wait", RestartCount: 6, State: waiting("CrashLoopBackOff", ""),
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}}
	wantTop(t, diagnose(t, cluster(nil, w), "deployment", "api"), model.CatCrashLoop, "exits repeatedly")
}

func TestDiagnoseUpstreamDependency(t *testing.T) {
	front := notReady("front", []string{"sh", "-c", "wget -q -O /dev/null http://back:8080/healthz"})
	ev := event("front-abc12-x1", "Unhealthy", "Readiness probe failed: command timed out", 19)
	res := diagnose(t, cluster([]runtime.Object{ev}, front, brokenImage("back")), "deployment", "front")
	wantTop(t, res, model.CatUpstream, "service back has no ready endpoints (pod back-abc12-x1: ImagePullBackOff)")
	if res.Incident.Status != "UPSTREAMDOWN" {
		t.Errorf("status = %s", res.Incident.Status)
	}
	for _, f := range res.Findings {
		if f.Analyzer == "imagepull" {
			t.Error("the backend's failure was reported as a failure of the frontend")
		}
	}
}

func TestDiagnoseFollowsDependenciesToTheRoot(t *testing.T) {
	front := notReady("front", nil, corev1.EnvVar{Name: "BACK_URL", Value: "http://back:8080"})
	back := notReady("back", nil, corev1.EnvVar{Name: "DB_HOST", Value: "db"})
	ev := event("front-abc12-x1", "Unhealthy", "Readiness probe failed: HTTP probe failed with statuscode: 503", 5)
	res := diagnose(t, cluster([]runtime.Object{ev}, front, back, brokenImage("db")), "deployment", "front")
	wantTop(t, res, model.CatUpstream, "it waits for service db, which is also down")
}

// A dependency that works must not be blamed, and neither must one the healthy
// target does not suffer from.
func TestUpstreamNeedsBothSides(t *testing.T) {
	env := corev1.EnvVar{Name: "BACK_URL", Value: "http://back:8080"}
	ev := event("front-abc12-x1", "Unhealthy", "Readiness probe failed: HTTP probe failed with statuscode: 500", 5)
	res := diagnose(t, cluster([]runtime.Object{ev}, notReady("front", nil, env), healthy("back")), "deployment", "front")
	wantTop(t, res, model.CatProbe, "Probe failing")

	ok := healthy("front")
	ok.spec.Containers[0].Env = []corev1.EnvVar{env}
	res = diagnose(t, cluster(nil, ok, brokenImage("back")), "deployment", "front")
	if top := topHypothesis(res); top != nil {
		t.Errorf("healthy workload blamed: %q", top.Claim)
	}
}

func TestEnvValuesAreNotRecorded(t *testing.T) {
	front := notReady("front", nil, corev1.EnvVar{Name: "DB_URL", Value: "postgres://admin:hunter2@back:5432/app"})
	res := diagnose(t, cluster(nil, front, brokenImage("back")), "deployment", "front")
	found := false
	for _, o := range res.Observations {
		found = found || o.Kind == "dependency.state"
		for k, v := range o.Payload {
			if s, ok := v.(string); ok && strings.Contains(s, "hunter2") {
				t.Errorf("%s.%s holds an env value: %q", o.Kind, k, s)
			}
		}
	}
	if !found {
		t.Error("the dependency was not found in a URL with credentials")
	}
}

func TestDiagnoseServiceTarget(t *testing.T) {
	front := notReady("front", nil, corev1.EnvVar{Name: "BACK_URL", Value: "http://back:8080"})
	res := diagnose(t, cluster(nil, front, brokenImage("back")), "service", "back")
	wantTop(t, res, model.CatImage, "")
	var who []string
	for _, o := range res.Observations {
		if o.Kind == "dependency.dependent" {
			who = append(who, o.Payload["dependent"].(string))
		}
	}
	if len(who) != 1 || who[0] != "front" {
		t.Errorf("blast radius = %v, want [front]", who)
	}
}

func TestDiagnoseServiceThatSelectsNothing(t *testing.T) {
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "typo", Namespace: "prod"},
		Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "wbe"}}}
	res := diagnose(t, cluster([]runtime.Object{svc}, healthy("web")), "service", "typo")
	wantTop(t, res, model.CatService, "selects no pods")
}

// Running pods that are not ready are in the endpoints object as not ready.
// The selector is fine.
func TestNotReadyPodsAreNotASelectorMismatch(t *testing.T) {
	ev := event("web-abc12-x1", "Unhealthy", "Readiness probe failed: HTTP probe failed with statuscode: 500", 9)
	res := diagnose(t, cluster([]runtime.Object{ev}, notReady("web", nil)), "service", "web")
	wantTop(t, res, model.CatProbe, "Probe failing")
}

func TestDiagnoseEviction(t *testing.T) {
	msg := `Usage of EmptyDir volume "scratch" exceeds the limit "16Mi". `
	w := healthy("load")
	w.status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: msg}
	res := diagnose(t, cluster(nil, w), "deployment", "load")
	wantTop(t, res, model.CatStorage, `more than 16Mi to emptyDir volume "scratch"`)
	if res.Incident.Status != "EVICTED" {
		t.Errorf("status = %s", res.Incident.Status)
	}
}

func TestUnknownIsReportedAsUnknown(t *testing.T) {
	w := notReady("web", nil) // runs, not ready, and nothing says why
	objs := w.objects()[:3]
	res := diagnose(t, fake.NewSimpleClientset(objs...), "deployment", "web")
	if top := topHypothesis(res); top != nil {
		t.Fatalf("claimed %q without evidence", top.Claim)
	}
	if res.Incident.Status != model.StatusUnknown || len(res.Incident.Unexplained) == 0 {
		t.Errorf("status = %s, unexplained = %v", res.Incident.Status, res.Incident.Unexplained)
	}
}

func TestStatefulSetTarget(t *testing.T) {
	sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", UID: "s1"}}
	w := brokenImage("db")
	pod := w.objects()[2].(*corev1.Pod)
	pod.OwnerReferences = []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", UID: "s1"}}
	wantTop(t, diagnose(t, fake.NewSimpleClientset(sts, pod), "statefulset", "db"), model.CatImage, "")
}

func TestTinyCPULimitBeatsTheProbe(t *testing.T) {
	w := healthy("slow")
	w.spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m")}
	ev := event("slow-abc12-x1", "Unhealthy", "Liveness probe failed: command timed out after 1s", 9)
	res := diagnose(t, cluster([]runtime.Object{ev}, w), "deployment", "slow")
	if top := topHypothesis(res); top == nil || top.Category != model.CatCPU {
		t.Fatalf("top = %+v, want cpu-throttling", top)
	}
}

// A target that cannot be read must not look healthy, least of all to a deploy
// gate.
func TestUnreadableTargetIsNotHealthy(t *testing.T) {
	req := &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "typo"}, Window: api.Since(time.Hour)}
	res, err := newEngine(k8scollect.New(cluster(nil, healthy("web")))).Investigate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Incident.Status != model.StatusNoData {
		t.Errorf("status = %s, want %s", res.Incident.Status, model.StatusNoData)
	}
	gate := exitGate{threshold: "critical"}
	if ex, ok := gate.finish(nil, res).(*exitError); !ok || ex.code != exitFailed {
		t.Errorf("gate = %v, want exit code %d", ex, exitFailed)
	}
}

func oomKilled(state corev1.ContainerState, ready bool, finished time.Duration) workload {
	w := healthy("cache")
	w.spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")}
	w.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", Ready: ready, RestartCount: 4, State: state,
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: ago(finished)}}}
	return w
}

// The kill is only in lastState once the container restarts. Until 1.1 these
// two read as healthy and as a plain crash loop.
func TestDiagnoseOOMKillAfterTheRestart(t *testing.T) {
	for name, w := range map[string]workload{
		"running again": oomKilled(running(true, 4*time.Minute), true, 5*time.Minute),
		"backing off":   oomKilled(waiting("CrashLoopBackOff", "back-off 5m0s"), false, 2*time.Minute),
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnose(t, cluster(nil, w), "deployment", "cache")
			if top := topHypothesis(res); top == nil || top.Category != model.CatMemory {
				t.Fatalf("top = %+v, want memory (status %s)", top, res.Incident.Status)
			}
			if res.Incident.Status != "OOMKILLED" {
				t.Errorf("status = %s", res.Incident.Status)
			}
		})
	}
}

func TestOldOOMKillIsNotAnIncident(t *testing.T) {
	res := diagnose(t, cluster(nil, oomKilled(running(true, 50*time.Hour), true, 50*time.Hour)), "deployment", "cache")
	if top := topHypothesis(res); top != nil || res.Incident.Status != "INVESTIGATED" {
		t.Errorf("status %s, top %+v", res.Incident.Status, top)
	}
}

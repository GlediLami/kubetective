package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// Incidents that no crash loop shows.

const quotaMsg = `pods "api-6d8-" is forbidden: exceeded quota: compute, requested: limits.memory=1Gi, used: limits.memory=4Gi, limited: limits.memory=4Gi`

func eventOn(kind, name, reason, msg string) *corev1.Event {
	e := event(name, reason, msg, 5)
	e.InvolvedObject.Kind = kind
	return e
}

func blockedDeployment(msg string) *appsv1.Deployment {
	n := int32(3)
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod", UID: "d-api", CreationTimestamp: ago(10 * time.Minute)},
		Spec:   appsv1.DeploymentSpec{Replicas: &n},
		Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Reason: "FailedCreate", Message: msg}}}}
}

func TestDiagnoseQuota(t *testing.T) {
	c := fake.NewSimpleClientset(blockedDeployment(quotaMsg))
	for _, target := range [][2]string{{"deployment", "api"}, {"namespace", "prod"}} {
		res := diagnose(t, c, target[0], target[1])
		wantTop(t, res, model.CatCreateBlocked, "the quota compute is used up (requested limits.memory=1Gi, used limits.memory=4Gi, limit limits.memory=4Gi)")
		if res.Incident.Severity != model.SevHigh || res.Incident.Status != "CREATEBLOCKED" {
			t.Errorf("%s: %+v", target[0], res.Incident)
		}
	}
}

func TestDiagnoseRefusedPods(t *testing.T) {
	for msg, want := range map[string]string{
		`pods "a" is forbidden: violates PodSecurity "restricted:latest": allowPrivilegeEscalation != false`: `Pod Security level "restricted:latest"`,
		`admission webhook "policy.example.com" denied the request: no latest tag`:                           "webhook policy.example.com denied",
		`Internal error occurred: failed calling webhook "inject.example.com": connection refused`:           "webhook inject.example.com does not answer",
		`pods "a" is forbidden: error looking up service account prod/api: serviceaccount "api" not found`:   `service account "api" does not exist`,
		`pods "a" is forbidden: maximum memory usage per Container is 1Gi, but limit is 2Gi`:                 "LimitRange",
		`something new`: "the API server refuses them",
	} {
		wantTop(t, diagnose(t, fake.NewSimpleClientset(blockedDeployment(msg)), "deployment", "api"), model.CatCreateBlocked, want)
	}
}

func TestStatefulSetWithoutPods(t *testing.T) {
	n := int32(1)
	set := func(have int32) *appsv1.StatefulSet {
		return &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", UID: "s", CreationTimestamp: ago(time.Hour)},
			Spec: appsv1.StatefulSetSpec{Replicas: &n}, Status: appsv1.StatefulSetStatus{Replicas: have}}
	}
	ev := eventOn("StatefulSet", "db", "FailedCreate", quotaMsg)
	wantTop(t, diagnose(t, fake.NewSimpleClientset(set(0), ev), "statefulset", "db"), model.CatCreateBlocked, "quota compute")
	// The event outlives the problem.
	if res := diagnose(t, fake.NewSimpleClientset(set(1), ev), "statefulset", "db"); len(res.Hypotheses) != 0 {
		t.Errorf("fixed: %+v", res.Hypotheses)
	}
	if res := diagnose(t, fake.NewSimpleClientset(set(0)), "statefulset", "db"); res.Incident.Status != model.StatusUnknown {
		t.Errorf("no pods and no reason must read as unknown, got %s", res.Incident.Status)
	}
}

func node(ready corev1.ConditionStatus) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
		{Type: corev1.NodeReady, Status: ready, Reason: "NodeStatusUnknown", Message: "Kubelet stopped posting node status.", LastTransitionTime: ago(5 * time.Minute)}}}}
}

func TestDiagnoseNodeNotReady(t *testing.T) {
	res := diagnose(t, cluster([]runtime.Object{node(corev1.ConditionUnknown)}, notReady("api", nil)), "deployment", "api")
	wantTop(t, res, model.CatNodeDown, "Node node-a is not ready: its kubelet stopped answering")
	if res.Incident.Status != "NODENOTREADY" {
		t.Errorf("status %s", res.Incident.Status)
	}
	if res := diagnose(t, cluster([]runtime.Object{node(corev1.ConditionTrue)}, healthy("api")), "deployment", "api"); len(res.Hypotheses) != 0 || res.Incident.Status == model.StatusUnknown {
		t.Errorf("ready node: %+v", res.Incident)
	}
}

func TestDiagnoseServicePorts(t *testing.T) {
	build := func(target intstr.IntOrString) *fake.Clientset {
		w := healthy("api")
		w.spec.Containers[0].Ports = []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}}
		objs := w.objects()
		for _, o := range objs {
			if s, ok := o.(*corev1.Service); ok {
				s.Spec.Ports[0].TargetPort = target
			}
		}
		return fake.NewSimpleClientset(objs...)
	}
	wantTop(t, diagnose(t, build(intstr.FromString("web")), "service", "api"), model.CatService, `the port name "web"`)
	// Declaring a port is optional: a hint, not a fault.
	res := diagnose(t, build(intstr.FromInt32(9999)), "service", "api")
	if len(res.Hypotheses) != 0 || res.Incident.Status == model.StatusUnknown || !strings.Contains(fmt.Sprint(res.EvidenceGaps), "port 9999") {
		t.Errorf("undeclared number: status %s, gaps %v, %v", res.Incident.Status, res.EvidenceGaps, res.Hypotheses)
	}
	for _, ok := range []intstr.IntOrString{intstr.FromString("http"), intstr.FromInt32(8080), {}} {
		if res := diagnose(t, build(ok), "service", "api"); len(res.Hypotheses)+len(res.EvidenceGaps) != 0 {
			t.Errorf("port %v: %v %v", ok, res.Hypotheses, res.EvidenceGaps)
		}
	}
}

func TestDiagnoseLoadBalancerPending(t *testing.T) {
	svc := func(age time.Duration, ip string) *corev1.Service {
		s := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod", CreationTimestamp: ago(age)}, Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer}}
		if ip != "" {
			s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: ip}}
		}
		return s
	}
	failed := eventOn("Service", "web", "SyncLoadBalancerFailed", "Error syncing load balancer: quota of 5 reached")
	// Silence is weak evidence, so the score says so.
	noController := func(res *api.InvestigationResult) {
		t.Helper()
		top := topHypothesis(res)
		if top == nil || top.Category != model.CatLoadBalancer || !strings.Contains(top.Claim, "probably no load balancer controller") || top.Score.Score > 0.8 {
			t.Errorf("top = %+v", top)
		}
	}
	noController(diagnose(t, fake.NewSimpleClientset(svc(time.Hour, "")), "service", "web"))
	wantTop(t, diagnose(t, fake.NewSimpleClientset(svc(time.Hour, ""), failed), "service", "web"), model.CatLoadBalancer, "reports an error")
	noController(diagnose(t, fake.NewSimpleClientset(svc(time.Hour, "")), "namespace", "prod"))
	for name, s := range map[string]*corev1.Service{"young": svc(30*time.Second, ""), "assigned": svc(time.Hour, "203.0.113.7")} {
		if res := diagnose(t, fake.NewSimpleClientset(s), "service", "web"); len(res.Hypotheses) != 0 || res.Incident.Status == model.StatusUnknown {
			t.Errorf("%s: %+v", name, res.Incident)
		}
	}
}

// starting has a node, and its container has not been created.
func starting(name string, state corev1.ContainerState) workload {
	w := healthy(name)
	w.age = 10 * time.Minute
	w.status.Phase = corev1.PodPending
	w.status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: state}}
	return w
}

func TestDiagnoseStartProblems(t *testing.T) {
	creating := waiting("ContainerCreating", "")
	for _, tc := range []struct {
		name, reason, msg string
		cat               model.HypothesisCategory
		want              string
	}{
		{"multi attach", "FailedAttachVolume", `Multi-Attach error for volume "pvc-1" Volume is already exclusively attached to one node and can't be attached to another`, model.CatVolumeAttach, "Volume pvc-1 is still attached to another node"},
		{"mount timeout", "FailedMount", `Unable to attach or mount volumes: unmounted volumes=[data], unattached volumes=[data]: timed out waiting for the condition`, model.CatVolumeAttach, "cannot mount the volume data"},
		{"cni", "FailedCreatePodSandBox", `Failed to create pod sandbox: plugin type="calico" failed (add): cni plugin not initialized`, model.CatNetwork, "network plugin (CNI)"},
		{"no ip", "FailedCreatePodSandBox", `Failed to create pod sandbox: failed to allocate for range 0: no IP addresses available in range set`, model.CatNetwork, "no free IP address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := event("api-abc12-x1", tc.reason, tc.msg, 4)
			wantTop(t, diagnose(t, cluster([]runtime.Object{ev}, starting("api", creating)), "deployment", "api"), tc.cat, tc.want)
			if res := diagnose(t, cluster([]runtime.Object{ev}, healthy("api")), "deployment", "api"); len(res.Hypotheses) != 0 {
				t.Errorf("the pod came up, but: %+v", res.Hypotheses[0].Claim)
			}
		})
	}
	// A missing Secret also causes a mount timeout. The Secret is the cause.
	wantTop(t, diagnose(t, cluster([]runtime.Object{
		event("api-abc12-x1", "FailedMount", `MountVolume.SetUp failed for volume "tls" : secret "tls-cert" not found`, 9),
		&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "second", Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "api-abc12-x1"},
			Reason: "FailedMount", Message: "Unable to attach or mount volumes: unmounted volumes=[tls]: timed out", LastTimestamp: ago(time.Minute)},
	}, starting("api", creating)), "deployment", "api"), model.CatMissingSecret, "tls-cert")

	for state, want := range map[*corev1.ContainerState]string{
		ptr(waiting("CreateContainerError", `failed to generate container spec: exec: "/app/run": permission denied`)): `no permission to run "/app/run"`,
		ptr(waiting("RunContainerError", `exec: "serve": executable file not found in $PATH: unknown`)):                `the command "serve" does not exist in the image`,
		ptr(waiting("CreateContainerConfigError", `container has runAsNonRoot and image will run as root`)):            "runs as root",
	} {
		wantTop(t, diagnose(t, cluster(nil, starting("api", *state)), "deployment", "api"), model.CatContainerStart, want)
	}
	wantTop(t, diagnose(t, cluster(nil, starting("api", waiting("InvalidImageName", `couldn't parse image name "App:1"`))), "deployment", "api"), model.CatImage, "")

	// After a few tries the kubelet reports a crash loop. The reason is in the
	// last termination.
	w := starting("api", waiting("CrashLoopBackOff", "back-off 40s"))
	w.status.Phase = corev1.PodRunning
	w.status.ContainerStatuses[0].RestartCount = 4
	w.status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "StartError", ExitCode: 128, Message: `exec: "serve": executable file not found in $PATH`, FinishedAt: ago(time.Minute)}
	wantTop(t, diagnose(t, cluster(nil, w), "deployment", "api"), model.CatContainerStart, `"serve" does not exist`)
}

func ptr[T any](v T) *T { return &v }

func failedJob(name string, reason string, exit corev1.ContainerStateTerminated) []runtime.Object {
	uid := types.UID("j-" + name)
	exit.FinishedAt = ago(5 * time.Minute)
	return []runtime.Object{
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", UID: uid, CreationTimestamp: ago(10 * time.Minute),
			OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "backup", UID: "cj"}}},
			Status: batchv1.JobStatus{Failed: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: reason, LastTransitionTime: ago(5 * time.Minute)}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name + "-p", Namespace: "prod", CreationTimestamp: ago(10 * time.Minute), OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: name, UID: uid}}},
			Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "backup:1"}}},
			Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Terminated: &exit}}}}},
	}
}

func TestDiagnoseFailedJob(t *testing.T) {
	cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "prod", UID: "cj"}}
	one := append(failedJob("backup-1", "BackoffLimitExceeded", corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 3}), cj)
	for _, target := range [][2]string{{"job", "backup-1"}, {"cronjob", "backup"}, {"pod", "backup-1-p"}} {
		wantTop(t, diagnose(t, fake.NewSimpleClientset(one...), target[0], target[1]), model.CatJob, "Job backup-1 failed: its container exits with code 3")
	}
	wantTop(t, diagnose(t, fake.NewSimpleClientset(failedJob("b", "DeadlineExceeded", corev1.ContainerStateTerminated{ExitCode: 143, Reason: "Error"})...), "job", "b"), model.CatJob, "activeDeadlineSeconds")
	wantTop(t, diagnose(t, fake.NewSimpleClientset(failedJob("b", "BackoffLimitExceeded", corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"})...), "job", "b"), model.CatMemory, "")

	// The next run succeeded, so the failure is over.
	done := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "backup-2", Namespace: "prod", UID: "j2", CreationTimestamp: ago(2 * time.Minute),
		OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: "backup", UID: "cj"}}}, Status: batchv1.JobStatus{Succeeded: 1}}
	if res := diagnose(t, fake.NewSimpleClientset(append(one, done)...), "cronjob", "backup"); len(res.Hypotheses) != 0 {
		t.Errorf("recovered: %s", res.Hypotheses[0].Claim)
	}
}

func TestDiagnoseTerminating(t *testing.T) {
	stuck := func(d time.Duration, finalizers ...string) *fake.Clientset {
		objs := healthy("api").objects()
		for _, o := range objs {
			if p, ok := o.(*corev1.Pod); ok {
				at := ago(d)
				p.DeletionTimestamp, p.Finalizers = &at, finalizers
			}
		}
		return fake.NewSimpleClientset(append(objs, node(corev1.ConditionTrue))...)
	}
	res := diagnose(t, stuck(10*time.Minute, "example.com/cleanup"), "deployment", "api")
	wantTop(t, res, model.CatTerminating, "waits for the finalizer example.com/cleanup")
	for _, r := range res.Recommendations {
		if !strings.Contains(r.Reason, "skips the cleanup") {
			t.Errorf("recommendation %+v", r)
		}
	}
	if res := diagnose(t, stuck(20*time.Second, "example.com/cleanup"), "deployment", "api"); len(res.Hypotheses) != 0 {
		t.Errorf("normal deletion: %+v", res.Hypotheses[0].Claim)
	}

	at := ago(time.Hour)
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod", DeletionTimestamp: &at, Finalizers: []string{"x"}}, Status: corev1.NamespaceStatus{Conditions: []corev1.NamespaceCondition{
		{Type: corev1.NamespaceDeletionDiscoveryFailure, Status: corev1.ConditionTrue, Message: "unable to retrieve the complete list of server APIs: metrics.k8s.io/v1beta1"}}}}
	wantTop(t, diagnose(t, fake.NewSimpleClientset(ns), "namespace", "prod"), model.CatTerminating, "APIService v1beta1.metrics.k8s.io does not work")
	// As a real API server reports it: both conditions, the vague one first.
	ns.Status.Conditions = []corev1.NamespaceCondition{
		{Type: corev1.NamespaceContentRemaining, Status: corev1.ConditionTrue, Message: "Some resources are remaining: configmaps. has 1 resource instances"},
		{Type: corev1.NamespaceFinalizersRemaining, Status: corev1.ConditionTrue, Message: "Some content in the namespace has finalizers remaining: example.com/cleanup in 1 resource instances"},
	}
	res = diagnose(t, fake.NewSimpleClientset(ns), "namespace", "prod")
	wantTop(t, res, model.CatTerminating, "objects in it wait for a finalizer")
	if label := topHypothesis(res).Score.Lines[1].Label; !strings.Contains(label, "example.com/cleanup") {
		t.Errorf("the finalizer is not named: %s", label)
	}
}

// WHAT CHANGED works without Git, and never shows an env value.
func TestRolloutDiff(t *testing.T) {
	w := oomKilled(running(true, time.Minute), true, 3*time.Minute)
	objs := w.objects()
	template := func(image, mem, secret string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image,
			Args: []string{"--token=" + secret}, Env: []corev1.EnvVar{{Name: "DB_PASSWORD", Value: secret}},
			Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(mem)}}}}}}
	}
	var name string
	for _, o := range objs {
		if rs, ok := o.(*appsv1.ReplicaSet); ok {
			name = rs.OwnerReferences[0].Name
			rs.Annotations = map[string]string{"deployment.kubernetes.io/revision": "5"}
			rs.Spec.Template = template("shop:2", "256Mi", "hunter2-new")
			rs.CreationTimestamp = ago(8 * time.Minute)
			old := rs.DeepCopy()
			old.Name, old.UID, old.CreationTimestamp = "old", "old", ago(5*time.Hour)
			old.Annotations = map[string]string{"deployment.kubernetes.io/revision": "4"}
			old.Spec.Template = template("shop:1", "1Gi", "hunter2-old")
			objs = append(objs, old)
			break
		}
	}
	res := diagnose(t, fake.NewSimpleClientset(objs...), "deployment", name)
	want := "rollout of revision 5 changed image of app: shop:1 to shop:2, memory limit of app: 1Gi to 256Mi, env DB_PASSWORD of app, command or arguments of app"
	found := false
	for _, c := range res.Changes {
		found = found || c.Description == want
	}
	if !found {
		t.Errorf("changes = %+v", res.Changes)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "hunter2") {
		t.Error("an env value or argument reached the result")
	}
}

// The recordings in scenarios/ that say "from the fake cluster" and concern
// workloads without a crash loop come from here.
func TestWorkloadScenarios(t *testing.T) {
	creating := waiting("ContainerCreating", "")
	noStart := starting("api", waiting("CrashLoopBackOff", "back-off 40s restarting failed container"))
	noStart.status.Phase = corev1.PodRunning
	noStart.status.ContainerStatuses[0].RestartCount = 4
	noStart.status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "StartError", ExitCode: 128,
		Message: `failed to create containerd task: exec: "serve": executable file not found in $PATH: unknown`, FinishedAt: ago(time.Minute)}
	at := ago(time.Hour)
	lb := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod", CreationTimestamp: ago(time.Hour)}, Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer}}
	for _, s := range []struct {
		name, kind, target string
		c                  *fake.Clientset
		cat                model.HypothesisCategory
	}{
		{"quota-exceeded", "deployment", "api", fake.NewSimpleClientset(blockedDeployment(quotaMsg)), model.CatCreateBlocked},
		{"node-not-ready", "deployment", "api", cluster([]runtime.Object{node(corev1.ConditionUnknown)}, notReady("api", nil)), model.CatNodeDown},
		{"loadbalancer-pending", "service", "web", fake.NewSimpleClientset(lb, eventOn("Service", "web", "SyncLoadBalancerFailed", "Error syncing load balancer: failed to ensure load balancer: too many load balancers")), model.CatLoadBalancer},
		{"volume-multi-attach", "deployment", "api", cluster([]runtime.Object{event("api-abc12-x1", "FailedAttachVolume", `Multi-Attach error for volume "pvc-1" Volume is already exclusively attached to one node and can't be attached to another`, 4)}, starting("api", creating)), model.CatVolumeAttach},
		{"sandbox-cni-failure", "deployment", "api", cluster([]runtime.Object{event("api-abc12-x1", "FailedCreatePodSandBox", `Failed to create pod sandbox: plugin type="calico" failed (add): cni plugin not initialized`, 7)}, starting("api", creating)), model.CatNetwork},
		{"command-not-found", "deployment", "api", cluster(nil, noStart), model.CatContainerStart},
		{"failed-job", "job", "backup-1", fake.NewSimpleClientset(failedJob("backup-1", "BackoffLimitExceeded", corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 3})...), model.CatJob},
		{"namespace-terminating", "namespace", "prod", fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod", DeletionTimestamp: &at, Finalizers: []string{"x"}},
			Status: corev1.NamespaceStatus{Conditions: []corev1.NamespaceCondition{{Type: corev1.NamespaceFinalizersRemaining, Status: corev1.ConditionTrue, Message: "Some content in the namespace has finalizers remaining: example.com/cleanup in 1 resource instances"}}}}), model.CatTerminating},
	} {
		t.Run(s.name, func(t *testing.T) { wantTop(t, diagnose(t, s.c, s.kind, s.target), s.cat, "") })
	}
}

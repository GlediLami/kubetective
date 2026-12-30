package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/collect"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// expect checks the first cause. An empty want means that nothing is wrong. None
// of these incidents came with a rollout, a wrong port or a workload scaled to 0.
func expect(t *testing.T, res *api.InvestigationResult, want string) {
	t.Helper()
	top := ""
	if len(res.Hypotheses) > 0 {
		top = res.Hypotheses[0].Claim
	}
	if (want == "") != (top == "") || !strings.Contains(top, want) {
		t.Errorf("top = %q, want %q", top, want)
	}
	for _, never := range []string{"came with the last rollout", "Wrong port", "scaled to 0"} {
		if strings.Contains(top, never) {
			t.Errorf("top = %q", top)
		}
	}
}

func crdiag(t *testing.T, c *fake.Clientset, group, kind, plural string, cr *unstructured.Unstructured) *api.InvestigationResult {
	crd := customObj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", plural+"."+group, map[string]any{"spec": map[string]any{
		"group": group, "scope": "Namespaced", "names": map[string]any{"plural": plural, "singular": "x", "kind": kind},
		"versions": []any{map[string]any{"name": "v1", "served": true, "subresources": map[string]any{"status": map[string]any{}}}}}})
	kinds := map[schema.GroupVersionResource]string{
		{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}: "CustomResourceDefinitionList",
		{Group: group, Version: "v1", Resource: plural}:                                       kind + "List",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}:           "HTTPRouteList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:             "GatewayList",
		{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}:                   "CertificateList",
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, crd, cr)
	res, err := newEngine(k8scollect.New(c).WithDynamic(dyn)).Investigate(context.Background(), &api.InvestigationRequest{
		Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "orders"}, Window: api.Since(30 * time.Minute), Scope: api.ScopeOptions{Logs: true}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestNoFalseBlameCustom(t *testing.T) {
	w := starting("orders", waiting("CreateContainerConfigError", `secret "orders" not found`))
	w.spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "orders"}}}}
	cond := func(r, m string) map[string]any {
		return map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": r, "message": m}}}
	}
	// KEDA ScaledObject that scales the deployment of the same name
	expect(t, crdiag(t, cluster(nil, w), "keda.sh", "ScaledObject", "scaledobjects", customObj("keda.sh/v1", "ScaledObject", "prod", "orders-scaler", map[string]any{
		"spec": map[string]any{"scaleTargetRef": map[string]any{"name": "orders"}}, "status": cond("ScaledObjectCheckFailed", "target pods missing")})), "Missing Secret")
	// CR that consumes the same secret
	expect(t, crdiag(t, cluster(nil, w), "db.io", "Database", "databases", customObj("db.io/v1", "Database", "prod", "pg", map[string]any{
		"spec": map[string]any{"superuserSecret": "orders"}, "status": cond("SecretNotFound", "secret orders not found")})), "Missing Secret")
	// Istio DestinationRule without status
	w2 := notReady("orders", nil, corev1.EnvVar{Name: "DB_URL", Value: "http://main:8080/"})
	ev := event("orders-abc12-x1", "Unhealthy", "Readiness probe failed: HTTP probe failed with statuscode: 503", 9)
	expect(t, crdiag(t, cluster([]runtime.Object{ev}, w2, brokenImage("main")), "networking.istio.io", "DestinationRule", "destinationrules", customObj("networking.istio.io/v1", "DestinationRule", "prod", "main", map[string]any{"spec": map[string]any{"host": "main"}})), "service main has no ready")
}

func TestNoFalseBlamePassword(t *testing.T) {
	for _, u := range []string{"postgres://postgres:12345@postgres:8080/app", "postgres://main:8675@db.example.com:8080/app", "postgres:12345@tcp(postgres:8080)/app"} {
		w := notReady("orders", nil, corev1.EnvVar{Name: "DATABASE_URL", Value: u})
		ev := event("orders-abc12-x1", "Unhealthy", "Readiness probe failed: x", 9)
		res := diagnose(t, cluster([]runtime.Object{ev}, w, healthy("postgres"), healthy("main")), "deployment", "orders")
		expect(t, res, "Probe failing")
		for _, o := range res.Observations {
			if o.Kind == "dependency.state" {
				if o.Payload["missing_port"] != nil {
					t.Errorf("a password in the record: %v", o.Payload)
				}
			}
		}
	}
	w := notReady("orders", nil)
	w.spec.Containers[0].Args = []string{"--image=postgres:16"}
	expect(t, diagnose(t, cluster([]runtime.Object{event("orders-abc12-x1", "Unhealthy", "Readiness probe failed: x", 9)}, w, healthy("postgres")), "deployment", "orders"), "Probe failing")
}

type fixedC struct{ obs []model.Observation }

func (f fixedC) ID() string { return "fixed" }
func (f fixedC) Collect(context.Context, *collect.ScopePlan) ([]model.Observation, []model.SourceRef, error) {
	return f.obs, nil, nil
}

func TestNoFalseBlameLog(t *testing.T) {
	for _, c := range []struct {
		n     string
		want  string
		state workload
		line  string
	}{
		{"oom+rbac", "Memory exhaustion", oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute), `W0101 reflector.go: User "system:serviceaccount:prod:w" cannot list resource "nodes" in API group "" at the cluster scope`},
		{"tf cpu", "MODEL_PATH", oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute), "W tensorflow: Could not load dynamic library 'libcuda.so.1'; dlerror: libcuda.so.1: cannot open shared object file"},
	} {
		res := diagnose(t, cluster(nil, c.state), "deployment", c.state.name)
		obs := res.Observations
		if c.n == "tf cpu" {
			var o2 []model.Observation
			for _, o := range obs {
				if o.Payload["reason"] == "OOMKilled" {
					o.Payload["reason"], o.Payload["exit_code"] = "Error", int32(1)
				}
				o2 = append(o2, o)
			}
			obs = o2
		}
		var pod model.ResourceRef
		for _, o := range obs {
			if o.Kind == "pod.state" {
				pod = o.Resource
			}
		}
		obs = append(obs, model.Observation{ID: "log", Kind: "log.snippet", Timestamp: testNow, Resource: pod, Confidence: 1, Payload: map[string]any{"lines": []string{c.line, "ERROR: config key MODEL_PATH is not set"}, "line_count": 2}})
		r, err := newEngine(fixedC{obs}).Investigate(context.Background(), &api.InvestigationRequest{Target: pod, Window: api.Since(30 * time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, r, c.want)
	}
}

func TestNoFalseBlameHeldCrash(t *testing.T) {
	two, yes := int32(2), true
	crash := oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute)
	objs := crash.objects()
	for _, o := range objs {
		if d, ok := o.(*appsv1.Deployment); ok {
			d.Spec.Replicas, d.Spec.Paused = &two, true
			d.Spec.Template.Spec.Containers = []corev1.Container{{Name: "app", Image: "app:2"}}
		}
		if d, ok := o.(*appsv1.ReplicaSet); ok {
			d.Spec.Template.Spec.Containers = []corev1.Container{{Name: "app", Image: "app:1"}}
		}
	}
	// paused deployment, pod OOMKilled
	expect(t, diagnose(t, fake.NewSimpleClientset(objs...), "deployment", crash.name), "Memory exhaustion")
	var p *corev1.Pod
	for _, o := range objs {
		if q, ok := o.(*corev1.Pod); ok {
			p = q.DeepCopy()
		}
	}
	p.Name, p.OwnerReferences = "db-0", []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", UID: "s", Controller: &yes}}
	set := func(kind appsv1.StatefulSetUpdateStrategyType, part int32) *appsv1.StatefulSet {
		s := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", UID: "s", CreationTimestamp: ago(time.Hour)},
			Spec:   appsv1.StatefulSetSpec{Replicas: &two, UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: kind}},
			Status: appsv1.StatefulSetStatus{Replicas: 2, UpdatedReplicas: 1, CurrentRevision: "db-a", UpdateRevision: "db-b"}}
		if part > 0 {
			s.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{Partition: &part}
		}
		return s
	}
	// OnDelete, pod OOMKilled
	expect(t, diagnose(t, fake.NewSimpleClientset(set("OnDelete", 0), p), "statefulset", "db"), "Memory exhaustion")
	// healthy canary
	expect(t, diagnose(t, fake.NewSimpleClientset(set("RollingUpdate", 1)), "statefulset", "db"), "partition 1")
	rev := func(name string, n int64, img string, d time.Duration) *appsv1.ControllerRevision {
		return &appsv1.ControllerRevision{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: ago(d), OwnerReferences: []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", UID: "s", Controller: &yes}}}, Revision: n,
			Data: runtime.RawExtension{Raw: []byte(fmt.Sprintf(`{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"%s"}]}}}}`, img))}}
	}
	old := p.DeepCopy()
	old.Labels["controller-revision-hash"] = "db-a"
	st := ago(5 * time.Minute)
	old.CreationTimestamp, old.Status.StartTime = st, &st
	for i := range old.Status.ContainerStatuses {
		old.Status.ContainerStatuses[i].LastTerminationState = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(time.Minute)}}
	}
	// canary, pod-0 of the OLD revision was recreated after the rollout and crashes
	expect(t, diagnose(t, fake.NewSimpleClientset(set("RollingUpdate", 1), rev("db-a", 1, "app:1", time.Hour), rev("db-b", 2, "app:2", 10*time.Minute), old), "statefulset", "db"), "crash loop")
}

func TestNoFalseBlameDrain(t *testing.T) {
	one := intstr.FromInt32(2)
	pdb := func(exp, healthy, desired int32) *policyv1.PodDisruptionBudget {
		return &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: "b", Namespace: "prod"}, Spec: policyv1.PodDisruptionBudgetSpec{MinAvailable: &one, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}}},
			Status: policyv1.PodDisruptionBudgetStatus{ExpectedPods: exp, CurrentHealthy: healthy, DesiredHealthy: desired}}
	}
	n := worker("node-a", func(n *corev1.Node) { n.Spec.Unschedulable = true })
	// unready pod, healthy == desired: evictable under IfHealthyBudget
	expect(t, diagnose(t, cluster([]runtime.Object{pdb(3, 2, 2), n, event("api-abc12-x1", "Unhealthy", "Readiness probe failed: x", 9)}, notReady("api", nil)), "deployment", "api"), "Probe failing")
	// OOM on cordoned node
	w := oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute)
	b := pdb(3, 1, 2)
	b.Spec.Selector.MatchLabels["app"] = w.name
	expect(t, diagnose(t, cluster([]runtime.Object{b, n}, w), "deployment", w.name), "Memory exhaustion")
	// DaemonSet pod
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "ds-1", Namespace: "prod", Labels: map[string]string{"app": "api"}, OwnerReferences: []metav1.OwnerReference{{Kind: "DaemonSet", Name: "ds", UID: "x"}}}, Spec: corev1.PodSpec{NodeName: "node-a", Containers: []corev1.Container{{Name: "app"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true, State: running(true, time.Hour)}}}}
	expect(t, diagnose(t, fake.NewSimpleClientset(pdb(2, 2, 2), n, p, &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "ds", Namespace: "prod", UID: "x"}}), "pod", "ds-1"), "")
}

func TestNoFalseBlameSched(t *testing.T) {
	const gpu = corev1.ResourceName("nvidia.com/gpu")
	g := worker("gpu-a", func(n *corev1.Node) { n.Status.Allocatable[gpu] = resource.MustParse("8") })
	ask := func(q string) *corev1.Pod {
		return pendingPod(func(p *corev1.Pod) {
			p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{gpu: resource.MustParse(q)}
		})
	}
	user := ask("1")
	user.Name, user.Spec.NodeName, user.Status.Phase = "other-1", "gpu-a", corev1.PodRunning
	// wants 8, 1 of 8 in use
	expect(t, diagnose(t, fake.NewSimpleClientset(g, user, ask("8"), event("train-1", "FailedScheduling", "0/1 nodes are available: 1 Insufficient nvidia.com/gpu.", 3)), "pod", "train-1"), "no node has that many free")
	// anti-affinity on 2, cpu on 1
	cpu := pendingPod(func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{"cpu": resource.MustParse("1")}
	})
	expect(t, diagnose(t, fake.NewSimpleClientset(worker("a", nil), worker("b", nil), worker("c", nil), cpu, event("train-1", "FailedScheduling", "0/3 nodes are available: 1 Insufficient cpu, 2 node(s) didn't match pod anti-affinity rules.", 3)), "pod", "train-1"), "Insufficient cpu, 2")
}

func TestNoFalseBlameBlueGreen(t *testing.T) {
	zero, three := int32(0), int32(3)
	l := func(c string) map[string]string { return map[string]string{"app": "web", "color": c} }
	dep := func(c string, n *int32) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web-" + c, Namespace: "prod", UID: "u", CreationTimestamp: ago(time.Hour)}, Spec: appsv1.DeploymentSpec{Replicas: n, Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: l(c)}}},
			Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{Type: "ReplicaFailure", Status: "True", Reason: "FailedCreate", Message: "exceeded quota: q, requested: pods=1, used: pods=5, limited: pods=5"}}}}
	}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod", CreationTimestamp: ago(time.Hour)}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "web"}, Ports: []corev1.ServicePort{{Port: 80}}}}
	b := dep("blue", &zero)
	b.Status = appsv1.DeploymentStatus{}
	expect(t, diagnose(t, fake.NewSimpleClientset(b, dep("green", &three), svc), "service", "web"), "selects no pods")
}

func TestNoFalseBlameHPAGate(t *testing.T) {
	h := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod", CreationTimestamp: ago(time.Hour)},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{MaxReplicas: 5, ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{Kind: "Deployment", Name: "api"}},
		Status: autoscalingv2.HorizontalPodAutoscalerStatus{Conditions: []autoscalingv2.HorizontalPodAutoscalerCondition{{Type: autoscalingv2.ScalingActive, Status: "False", Reason: "FailedGetResourceMetric", LastTransitionTime: ago(5 * time.Second),
			Message: "the HPA was unable to compute the replica count: failed to get cpu utilization: did not receive metrics for targeted pods (pods might be unready)"}}}}
	// hpa inactive for 5 s
	expect(t, diagnose(t, cluster([]runtime.Object{h}, healthy("api")), "deployment", "api"), "")
	w := healthy("api")
	w.spec.ReadinessGates = []corev1.PodReadinessGate{{ConditionType: "target-health.elbv2.k8s.aws/x"}}
	w.status.Conditions = append(w.status.Conditions, corev1.PodCondition{Type: "target-health.elbv2.k8s.aws/x", Status: "False", Reason: "Target.FailedHealthChecks", Message: "Health checks failed with 404"})
	expect(t, diagnose(t, cluster(nil, w), "deployment", "api"), "404")
}

func TestNoFalseBlameWhilePaused(t *testing.T) {
	two := int32(2)
	mk := func(want string, w workload, ev ...runtime.Object) {
		objs := w.objects()
		for _, o := range objs {
			if d, ok := o.(*appsv1.Deployment); ok {
				d.Spec.Replicas, d.Spec.Paused = &two, true
				d.Spec.Template.Spec.Containers = []corev1.Container{{Name: "app", Image: "app:2"}}
			}
			if d, ok := o.(*appsv1.ReplicaSet); ok {
				d.Spec.Template.Spec.Containers = []corev1.Container{{Name: "app", Image: "app:1"}}
			}
		}
		expect(t, diagnose(t, fake.NewSimpleClientset(append(objs, ev...)...), "deployment", w.name), want)
	}
	mk("Probe failing", notReady("api", nil), event("api-abc12-x1", "Unhealthy", "Readiness probe failed: connection refused", 9))
	mk("Image pull failure", brokenImage("api"))
	c := oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute)
	for i := range c.status.ContainerStatuses {
		c.status.ContainerStatuses[i].LastTerminationState = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(time.Minute)}}
	}
	mk("crash loop", c)
	mk("service db does not exist", notReady("api", []string{"nc", "-z", "db.prod.svc", "5432"}), event("api-abc12-x1", "Unhealthy", "Readiness probe failed: x", 9))
}

func TestCallsDoNotGrowWithPods(t *testing.T) {
	const gpu = corev1.ResourceName("nvidia.com/gpu")
	var objs []runtime.Object
	for i := 0; i < 5; i++ {
		objs = append(objs, worker(fmt.Sprintf("g%d", i), func(n *corev1.Node) { n.Status.Allocatable[gpu] = resource.MustParse("1") }))
	}
	yes := true
	objs = append(objs, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "t", Namespace: "prod", UID: "d"}}, &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "t-1", Namespace: "prod", UID: "r", OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "t", UID: "d", Controller: &yes}}}})
	for i := 0; i < 100; i++ {
		objs = append(objs, pendingPod(func(p *corev1.Pod) {
			p.Name = fmt.Sprintf("t-1-%d", i)
			p.OwnerReferences = []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "t-1", UID: "r", Controller: &yes}}
			p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{gpu: resource.MustParse("1")}
		}))
	}
	c := fake.NewSimpleClientset(objs...)
	diagnose(t, c, "deployment", "t")
	n := map[string]int{}
	for _, a := range c.Actions() {
		k := a.GetVerb() + " " + a.GetResource().Resource
		if a.GetNamespace() == "" {
			k += " (all namespaces)"
		}
		n[k]++
	}
	if n["list pods (all namespaces)"] > 5 {
		t.Errorf("calls = %v", n)
	}
}

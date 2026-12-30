package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/analyze/logcause"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// Held rollouts, blocked drains, placement, autoscalers and custom resources.

func quiet(t *testing.T, res *api.InvestigationResult) {
	t.Helper()
	if len(res.Hypotheses) != 0 || res.Incident.Status == model.StatusUnknown {
		t.Errorf("nothing is wrong, got %s %+v", res.Incident.Status, res.Hypotheses)
	}
}

func worker(name string, change func(*corev1.Node)) *corev1.Node {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"kubernetes.io/hostname": name}},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse("32Gi"), corev1.ResourcePods: resource.MustParse("110")}}}
	if change != nil {
		change(n)
	}
	return n
}

func pendingPod(change func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "train-1", Namespace: "prod", CreationTimestamp: ago(10 * time.Minute)},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:1"}}}, Status: corev1.PodStatus{Phase: corev1.PodPending}}
	change(p)
	return p
}

func TestDiagnosePlacement(t *testing.T) {
	const gpu = corev1.ResourceName("nvidia.com/gpu")
	ask := func(name corev1.ResourceName, q string) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			p.Spec.Containers[0].Resources.Limits = corev1.ResourceList{name: resource.MustParse(q)}
		}
	}
	gpuNode := func(taint bool) *corev1.Node {
		return worker("gpu-a", func(n *corev1.Node) {
			n.Status.Allocatable[gpu] = resource.MustParse("1")
			if taint {
				n.Spec.Taints = []corev1.Taint{{Key: "nvidia.com/gpu", Effect: corev1.TaintEffectNoSchedule}}
			}
		})
	}
	cordon := func(n *corev1.Node) { n.Spec.Unschedulable, n.Labels["pool"] = true, "batch" }
	user := pendingPod(ask(gpu, "1"))
	user.Name, user.Spec.NodeName, user.Status.Phase = "other-1", "gpu-a", corev1.PodRunning
	for name, c := range map[string]struct {
		pod   func(*corev1.Pod)
		msg   string
		nodes []runtime.Object
		want  string
	}{
		"no such device":  {ask(gpu, "1"), "0/1 nodes are available: 1 Insufficient nvidia.com/gpu.", []runtime.Object{worker("a", nil)}, "no node offers nvidia.com/gpu"},
		"device in use":   {ask(gpu, "1"), "0/2 nodes are available: 2 Insufficient nvidia.com/gpu.", []runtime.Object{worker("a", nil), gpuNode(false), user}, "every nvidia.com/gpu is in use, by prod/other-1"},
		"taint":           {ask(gpu, "1"), "0/1 nodes are available: 1 node(s) had untolerated taint(s).", []runtime.Object{gpuNode(true)}, "has the taint nvidia.com/gpu:NoSchedule"},
		"too large":       {ask(corev1.ResourceCPU, "96"), "0/1 nodes are available: 1 Insufficient cpu.", []runtime.Object{worker("a", nil)}, "it asks for 96 of cpu, and the largest node has 8"},
		"full":            {ask(corev1.ResourceCPU, "4"), "0/1 nodes are available: 1 Insufficient cpu.", []runtime.Object{worker("a", nil)}, "the nodes that fit have less than 4 of cpu left"},
		"cordoned":        {func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"pool": "batch"} }, "0/2 nodes are available", []runtime.Object{worker("a", nil), worker("b", cordon)}, "every node that fits is cordoned (b)"},
		"no such label":   {func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"pool": "x"} }, "0/1 nodes are available", []runtime.Object{worker("a", nil)}, "none of the 1 nodes has the labels it asks for (pool=x)"},
		"scheduling gate": {func(p *corev1.Pod) { p.Spec.SchedulingGates = []corev1.PodSchedulingGate{{Name: "example.com/q"}} }, "", nil, "scheduling gate example.com/q"},
		"host port": {func(p *corev1.Pod) {
			p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 80, HostPort: 80}}
		},
			"0/1 nodes are available: 1 node(s) didn't have free ports for the requested pod ports.", []runtime.Object{worker("a", nil)}, "the host port 80/TCP it asks for is already used"},
		// The comparison knows nothing about spreading, so the scheduler speaks.
		"other rule": {func(*corev1.Pod) {}, "0/1 nodes are available: 1 node(s) didn't match pod topology spread constraints.", []runtime.Object{worker("a", nil)}, "topology spread constraints"},
	} {
		t.Run(name, func(t *testing.T) {
			objs := append(c.nodes, pendingPod(c.pod))
			if c.msg != "" {
				objs = append(objs, event("train-1", "FailedScheduling", c.msg, 3))
			}
			wantTop(t, diagnose(t, fake.NewSimpleClientset(objs...), "pod", "train-1"), model.CatScheduling, c.want)
		})
	}
	// A pod of a DaemonSet does not care about a cordon.
	daemon := pendingPod(func(p *corev1.Pod) {
		p.Spec.Tolerations = []corev1.Toleration{{Key: corev1.TaintNodeUnschedulable, Operator: corev1.TolerationOpExists}}
	})
	res := diagnose(t, fake.NewSimpleClientset(daemon, worker("b", cordon), event("train-1", "FailedScheduling", "1 node(s) didn't have enough something", 3)), "pod", "train-1")
	if strings.Contains(topHypothesis(res).Claim, "cordoned") {
		t.Errorf("claim %q", topHypothesis(res).Claim)
	}
	res = diagnose(t, fake.NewSimpleClientset(pendingPod(ask(corev1.ResourceCPU, "4")), worker("a", nil), event("train-1", "FailedScheduling", "0/1 nodes are available: 1 Insufficient cpu.", 3),
		event("train-1", "NotTriggerScaleUp", "pod didn't trigger scale-up: 1 max node group size reached", 2)), "pod", "train-1")
	wantTop(t, res, model.CatScheduling, "The cluster autoscaler adds no node: 1 max node group size reached")
}

func TestDiagnoseHeldRollouts(t *testing.T) {
	template := func(image string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image}}}}
	}
	two, yes := int32(2), true
	deployment := func(image string) *fake.Clientset {
		return fake.NewSimpleClientset(
			&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod", UID: "d", CreationTimestamp: ago(time.Hour)},
				Spec: appsv1.DeploymentSpec{Replicas: &two, Paused: true, Template: template(image)}, Status: appsv1.DeploymentStatus{Replicas: 2, AvailableReplicas: 2}},
			&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "prod", Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
				OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "web", UID: "d", Controller: &yes}}}, Spec: appsv1.ReplicaSetSpec{Template: template("web:1")}})
	}
	wantTop(t, diagnose(t, deployment("web:2"), "deployment", "web"), model.CatRollout, "is paused, so its new version does not reach the pods (changed: image of app: web:1 to web:2)")
	quiet(t, diagnose(t, deployment("web:1"), "deployment", "web")) // paused, and nothing waits

	set := func(partition, updated int32) *fake.Clientset {
		return fake.NewSimpleClientset(&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", UID: "s", CreationTimestamp: ago(time.Hour)},
			Spec: appsv1.StatefulSetSpec{Replicas: &two, UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: appsv1.RollingUpdateStatefulSetStrategyType,
				RollingUpdate: &appsv1.RollingUpdateStatefulSetStrategy{Partition: &partition}}},
			Status: appsv1.StatefulSetStatus{Replicas: 2, UpdatedReplicas: updated, CurrentRevision: "a", UpdateRevision: "b"}})
	}
	wantTop(t, diagnose(t, set(2, 0), "statefulset", "db"), model.CatRollout, "partition 2, so none of its 2 pods")
	// A canary was asked for. It is a hint and never a sure cause.
	if top := topHypothesis(diagnose(t, set(1, 1), "statefulset", "db")); top == nil || top.Score.Score > 0.7 {
		t.Errorf("canary: %+v", top)
	}
	quiet(t, diagnose(t, set(0, 1), "statefulset", "db")) // on its way

	ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "prod", UID: "x", CreationTimestamp: ago(time.Hour)},
		Spec:   appsv1.DaemonSetSpec{UpdateStrategy: appsv1.DaemonSetUpdateStrategy{Type: appsv1.OnDeleteDaemonSetStrategyType}},
		Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 3, CurrentNumberScheduled: 3}}
	wantTop(t, diagnose(t, fake.NewSimpleClientset(ds), "daemonset", "agent"), model.CatRollout, "OnDelete")
}

func TestDiagnoseStatefulSetRollout(t *testing.T) {
	three := int32(3)
	own := []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", UID: "s"}}
	rev := func(name string, n int64, age time.Duration, arg string) *appsv1.ControllerRevision {
		raw := fmt.Sprintf(`{"spec":{"template":{"$patch":"replace","spec":{"containers":[{"name":"app","image":"db:1","args":[%q]}]}}}}`, arg)
		return &appsv1.ControllerRevision{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: ago(age), OwnerReferences: own}, Revision: n, Data: runtime.RawExtension{Raw: []byte(raw)}}
	}
	at := ago(3 * time.Minute)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "db-2", Namespace: "prod", CreationTimestamp: at, OwnerReferences: own},
		Spec: corev1.PodSpec{NodeName: "node-a", Containers: []corev1.Container{{Name: "app", Image: "db:1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &at, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 4, State: waiting("CrashLoopBackOff", ""),
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2, Reason: "Error", FinishedAt: ago(time.Minute)}}}}}}
	c := fake.NewSimpleClientset(pod, rev("db-a", 1, time.Hour, "--old=hunter2"), rev("db-b", 2, 4*time.Minute, "--new=hunter2"),
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", UID: "s", CreationTimestamp: ago(time.Hour)}, Spec: appsv1.StatefulSetSpec{Replicas: &three},
			Status: appsv1.StatefulSetStatus{Replicas: 3, UpdatedReplicas: 1, CurrentRevision: "db-a", UpdateRevision: "db-b"}})
	for _, target := range [][2]string{{"statefulset", "db"}, {"pod", "db-2"}} {
		res := diagnose(t, c, target[0], target[1])
		wantTop(t, res, model.CatCrashLoop, "It came with the last rollout, which changed command or arguments of app. The rollout waits at this pod")
		if b, _ := json.Marshal(res); strings.Contains(string(b), "hunter2") {
			t.Error("an argument reached the result")
		}
	}
}

func TestDiagnoseDrain(t *testing.T) {
	build := func(cordoned bool, healthyPods int32) *fake.Clientset {
		one := intstr.FromInt32(1)
		return cluster([]runtime.Object{
			worker("node-a", func(n *corev1.Node) { n.Spec.Unschedulable = cordoned }),
			&policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"}, Spec: policyv1.PodDisruptionBudgetSpec{MinAvailable: &one, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}}},
				Status: policyv1.PodDisruptionBudgetStatus{ExpectedPods: 1, CurrentHealthy: healthyPods, DesiredHealthy: 1}}}, healthy("api"))
	}
	wantTop(t, diagnose(t, build(true, 1), "deployment", "api"), model.CatDrain, "The drain of node node-a cannot finish: PodDisruptionBudget api allows no eviction (minAvailable 1")
	quiet(t, diagnose(t, build(false, 1), "deployment", "api")) // no room, and nobody drains
}

func TestDiagnoseAutoscaler(t *testing.T) {
	build := func(age time.Duration, reason, msg string) *fake.Clientset {
		return cluster([]runtime.Object{&autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod", CreationTimestamp: ago(age)},
			Spec:   autoscalingv2.HorizontalPodAutoscalerSpec{ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{Kind: "Deployment", Name: "api"}, MaxReplicas: 5},
			Status: autoscalingv2.HorizontalPodAutoscalerStatus{Conditions: []autoscalingv2.HorizontalPodAutoscalerCondition{{Type: autoscalingv2.ScalingActive, Status: corev1.ConditionFalse, Reason: reason, Message: msg}}}}}, healthy("api"))
	}
	for msg, want := range map[string]string{
		"the HPA was unable to compute the replica count: failed to get cpu utilization: missing request for cpu in container app of Pod api-1":                                                                    "container app has no cpu request",
		"unable to get external metric prod/queue_depth/nil: unable to fetch metrics from external metrics API: the server could not find the requested resource (get queue_depth.external.metrics.k8s.io)":        "it cannot read the metric queue_depth, because no metrics adapter serves the external",
		"failed to get cpu utilization: unable to get metrics for resource cpu: unable to fetch metrics from resource metrics API: the server is currently unable to handle the request (get pods.metrics.k8s.io)": "metrics-server is missing or broken",
		"unable to get external metric prod/queue_depth/nil: no metrics returned from external metrics API":                                                                                                        "the metrics adapter knows no values for the metric queue_depth",
	} {
		wantTop(t, diagnose(t, build(time.Hour, "FailedGetMetric", msg), "deployment", "api"), model.CatAutoscaling, want)
	}
	quiet(t, diagnose(t, build(20*time.Second, "FailedGetResourceMetric", "no metrics yet"), "deployment", "api"))
	quiet(t, diagnose(t, build(time.Hour, "ScalingDisabled", "scaling is disabled since the replica count of the target is zero"), "deployment", "api"))
}

func TestDiagnoseWrongPortAndScaledDown(t *testing.T) {
	call := func(url string) *fake.Clientset {
		return cluster([]runtime.Object{event("shop-abc12-x1", "Unhealthy", "Readiness probe failed: ", 9)}, notReady("shop", []string{"wget", "-q", url}), healthy("prices"))
	}
	wantTop(t, diagnose(t, call("http://prices:9090/x"), "deployment", "shop"), model.CatUpstream, "calls service prices on port 9090, and the service only has port 8080")
	if top := topHypothesis(diagnose(t, call("http://prices:8080/x"), "deployment", "shop")); top != nil && top.Category == model.CatUpstream {
		t.Errorf("port 8080 is right: %q", top.Claim)
	}
	zero := int32(0)
	labels := map[string]string{"app": "prices"}
	c := cluster([]runtime.Object{event("shop-abc12-x1", "Unhealthy", "Readiness probe failed: ", 9),
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "prices", Namespace: "prod"}, Spec: corev1.ServiceSpec{Selector: labels, Ports: []corev1.ServicePort{{Port: 80}}}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "prices", Namespace: "prod"}, Spec: appsv1.DeploymentSpec{Replicas: &zero, Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}}}}},
		notReady("shop", []string{"wget", "-q", "http://prices/x"}))
	wantTop(t, diagnose(t, c, "service", "prices"), model.CatScaledDown, "because deployment/prices is scaled to 0")
	wantTop(t, diagnose(t, c, "deployment", "shop"), model.CatUpstream, "because deployment/prices is scaled to 0")
}

func customObj(apiVersion, kind, ns, name string, fields map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
	for k, v := range fields {
		u.Object[k] = v
	}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetCreationTimestamp(ago(time.Hour))
	return u
}

func TestDiagnoseCustomResource(t *testing.T) {
	crd := customObj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "databases.example.com", map[string]any{"spec": map[string]any{
		"group": "example.com", "scope": "Namespaced", "names": map[string]any{"plural": "databases", "singular": "database", "kind": "Database"},
		"versions": []any{map[string]any{"name": "v1", "served": true, "subresources": map[string]any{"status": map[string]any{}}}}}})
	kinds := map[schema.GroupVersionResource]string{
		{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}: "CustomResourceDefinitionList",
		{Group: "example.com", Version: "v1", Resource: "databases"}:                          "DatabaseList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}:           "HTTPRouteList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:             "GatewayList",
		{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}:                   "CertificateList",
	}
	denied := false
	run := func(c *fake.Clientset, cr *unstructured.Unstructured) *api.InvestigationResult {
		t.Helper()
		dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, crd, cr)
		if denied {
			dyn.PrependReactor("list", "databases", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "example.com", Resource: "databases"}, "", nil)
			})
		}
		res, err := newEngine(k8scollect.New(c).WithDynamic(dyn)).Investigate(context.Background(), &api.InvestigationRequest{
			Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "orders"}, Window: api.Since(30 * time.Minute), Scope: api.ScopeOptions{Logs: true}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	ready := func(status string) map[string]any {
		return map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": status, "reason": "QuotaExceeded", "message": "no space"}}}
	}
	w := starting("orders", waiting("CreateContainerConfigError", `secret "orders-db" not found`))
	w.spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "orders-db"}}}}
	one := int32(1)
	operator := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "database-operator", Namespace: "operators"}, Spec: appsv1.DeploymentSpec{Replicas: &one}}
	c := cluster([]runtime.Object{operator}, w)
	spec := map[string]any{"credentialsSecret": "orders-db"}
	wantTop(t, run(c, customObj("example.com/v1", "Database", "prod", "main", map[string]any{"spec": spec})), model.CatCustomResource,
		"Secret orders-db is missing, because Database main, which should provide it, is not ready: no operator has looked at it, probably because its operator operators/database-operator is down")
	wantTop(t, run(c, customObj("example.com/v1", "Database", "prod", "main", map[string]any{"spec": spec, "status": ready("False")})), model.CatCustomResource, "QuotaExceeded: no space")
	// A resource that is ready, or has nothing to do with the Secret, explains nothing.
	wantTop(t, run(c, customObj("example.com/v1", "Database", "prod", "main", map[string]any{"spec": spec, "status": ready("True")})), model.CatMissingSecret, "orders-db")
	wantTop(t, run(c, customObj("example.com/v1", "Database", "prod", "other", map[string]any{"status": ready("False")})), model.CatMissingSecret, "orders-db")

	waits := cluster([]runtime.Object{event("orders-abc12-x1", "Unhealthy", "Readiness probe failed: ", 9)}, notReady("orders", []string{"sh", "-c", "nc -z main 5432"}))
	wantTop(t, run(waits, customObj("example.com/v1", "Database", "prod", "main", map[string]any{"status": ready("False")})), model.CatCustomResource, "This pod waits for Database main")

	denied = true
	res := run(c, customObj("example.com/v1", "Database", "prod", "main", map[string]any{"spec": spec}))
	wantTop(t, res, model.CatMissingSecret, "orders-db")
	if len(res.EvidenceGaps) != 1 || !strings.Contains(res.EvidenceGaps[0].Description, "databases.example.com") {
		t.Errorf("gaps = %+v", res.EvidenceGaps)
	}
}

func TestDiagnoseLogCauses(t *testing.T) {
	// The fake API server always answers "fake logs", so the lines are put in here.
	run := func(crashed bool, gpu bool, line string) []model.Hypothesis {
		ref := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "app-1"}
		limits := map[string]string{}
		if gpu {
			limits["nvidia.com/gpu"] = "1"
		}
		obs := []model.Observation{{ID: "1", Kind: "log.snippet", Resource: ref, Payload: map[string]any{"lines": []string{"starting", line}}},
			{ID: "2", Kind: "container.spec", Resource: ref, Payload: map[string]any{"limits": limits}}}
		if crashed {
			obs = append(obs, model.Observation{ID: "3", Kind: "container.terminated", Resource: ref, Payload: map[string]any{"exit_code": 1, "reason": "Error"}})
		}
		_, hs, _, err := logcause.New().Analyze(context.Background(), &analyze.AnalysisInput{Observations: obs})
		if err != nil {
			t.Fatal(err)
		}
		return hs
	}
	for _, c := range []struct {
		line string
		gpu  bool
		cat  model.HypothesisCategory
		want string
	}{
		{`User "system:serviceaccount:prod:watcher" cannot list resource "pods" in API group "" in the namespace "prod"`, false, model.CatPermission, "ServiceAccount prod/watcher may not list pods in namespace prod"},
		{`{"msg":"User \\"system:serviceaccount:prod:w\\" cannot watch resource \\"ingresses\\" in API group \\"networking.k8s.io\\" at the cluster scope"}`, false, model.CatPermission, "may not watch ingresses.networking.k8s.io in the whole cluster"},
		{"exec /opt/agent: exec format error", false, model.CatContainerStart, "another CPU architecture"},
		{"torch.cuda.OutOfMemoryError: CUDA out of memory. Tried to allocate 2 GiB", true, model.CatGPU, "memory of the GPU is full"},
		{"RESOURCE_EXHAUSTED: Out of memory while trying to allocate 48 bytes.", true, model.CatGPU, "memory of the GPU is full"},
		{"RuntimeError: No CUDA GPUs are available", false, model.CatGPU, "the pod does not ask for one"},
		{"RuntimeError: No CUDA GPUs are available", true, model.CatGPU, "although the pod asks for one"},
	} {
		hs := run(true, c.gpu, c.line)
		if len(hs) != 1 || hs[0].Category != c.cat || !strings.Contains(hs[0].Claim, c.want) || hs[0].Score.Score < 0.9 {
			t.Errorf("%s: %+v", c.line, hs)
		}
	}
	if hs := run(false, true, "CUDA out of memory, retrying with a smaller batch"); len(hs) != 0 {
		t.Errorf("a pod that works: %+v", hs)
	}
	if hs := run(true, false, "java.lang.OutOfMemoryError: Java heap space"); len(hs) != 0 {
		t.Errorf("not a GPU: %+v", hs)
	}
}

func TestDiagnoseReadinessGateAndSuspended(t *testing.T) {
	w := healthy("api")
	w.spec.ReadinessGates = []corev1.PodReadinessGate{{ConditionType: "lb.example.com/target"}}
	wantTop(t, diagnose(t, cluster(nil, w), "deployment", "api"), model.CatReadinessGate, "nobody has set its readiness gate lb.example.com/target")
	w.status.Conditions = []corev1.PodCondition{{Type: "lb.example.com/target", Status: corev1.ConditionTrue}}
	quiet(t, diagnose(t, cluster(nil, w), "deployment", "api"))

	yes := true
	wantTop(t, diagnose(t, fake.NewSimpleClientset(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "prod"}, Spec: batchv1.JobSpec{Suspend: &yes}}), "job", "x"), model.CatSuspended, "suspended")
	wantTop(t, diagnose(t, fake.NewSimpleClientset(&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "prod"}, Spec: batchv1.CronJobSpec{Suspend: &yes}}), "cronjob", "x"), model.CatSuspended, "suspended")
}

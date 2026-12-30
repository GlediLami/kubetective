package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/model"
)

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }

func list(cpu, mem string) corev1.ResourceList {
	return corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem)}
}

func node(name string, change ...func(*corev1.Node)) *corev1.Node {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"kubernetes.io/hostname": name, "pool": "general"}},
		Status: corev1.NodeStatus{Allocatable: list("4", "8Gi"), NodeInfo: corev1.NodeSystemInfo{KubeletVersion: "v1.34.1"},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	n.Status.Allocatable[corev1.ResourcePods] = resource.MustParse("110")
	for _, f := range change {
		f(n)
	}
	return n
}

// pod is a healthy one of a Deployment. The app is in its name.
func pod(app, id, on string, change ...func(*corev1.Pod)) *corev1.Pod {
	yes := true
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: app + "-6d4cf56db6-" + id, Namespace: "prod", Labels: map[string]string{"app": app, "pod-template-hash": "6d4cf56db6"},
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: app + "-6d4cf56db6", Controller: &yes}}},
		Spec:   corev1.PodSpec{NodeName: on, Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{Requests: list("100m", "128Mi")}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	for _, f := range change {
		f(p)
	}
	return p
}

func budget(app string, desired, healthy, expected, allowed int32) *policyv1.PodDisruptionBudget {
	v := intstr.FromInt32(desired)
	return &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: app, Namespace: "prod"},
		Spec:   policyv1.PodDisruptionBudgetSpec{MinAvailable: &v, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}}},
		Status: policyv1.PodDisruptionBudgetStatus{DesiredHealthy: desired, CurrentHealthy: healthy, ExpectedPods: expected, DisruptionsAllowed: allowed}}
}

func client(objs ...runtime.Object) *fake.Clientset {
	c := fake.NewSimpleClientset(objs...)
	c.Discovery().(*fakediscovery.FakeDiscovery).FakedServerVersion = &version.Info{GitVersion: "v1.34.2"}
	return c
}

func run(t *testing.T, opt Options, objs ...runtime.Object) *Result {
	t.Helper()
	opt.Now = now
	res, err := Run(context.Background(), client(objs...), opt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func find(r *Result, kind string) *Finding {
	for i := range r.Findings {
		if r.Findings[i].Kind == kind {
			return &r.Findings[i]
		}
	}
	return nil
}

func withVolume(v corev1.VolumeSource, readOnly bool) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: v}}
		p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "data", MountPath: "/data", ReadOnly: readOnly}}
	}
}

func apart(p *corev1.Pod) {
	p.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{
		{TopologyKey: "kubernetes.io/hostname", LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": p.Labels["app"]}}}}}}
}

func claim(name string) corev1.VolumeSource {
	return corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name}}
}

func volume(claim, key, value string, src corev1.PersistentVolumeSource) *corev1.PersistentVolume {
	return &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-" + claim}, Spec: corev1.PersistentVolumeSpec{PersistentVolumeSource: src,
		ClaimRef: &corev1.ObjectReference{Namespace: "prod", Name: claim},
		NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{
			{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: key, Operator: corev1.NodeSelectorOpIn, Values: []string{value}}}}}}}}}
}

func hook(name, ns string) *admissionv1.ValidatingWebhookConfiguration {
	return &admissionv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: name}, Webhooks: []admissionv1.ValidatingWebhook{{Name: "check." + name + ".io",
		ClientConfig:      admissionv1.WebhookClientConfig{Service: &admissionv1.ServiceReference{Namespace: "prod", Name: name}},
		Rules:             []admissionv1.RuleWithOperations{{Operations: []admissionv1.OperationType{"CREATE"}, Rule: admissionv1.Rule{APIGroups: []string{""}, APIVersions: []string{"v1"}, Resources: []string{"pods"}}}},
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": ns}}}}}
}

func service(name string) *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": name}}}
}

func TestWhatADrainRunsInto(t *testing.T) {
	a, b := node("node-a"), node("node-b")
	two := func(app string, change ...func(*corev1.Pod)) []runtime.Object {
		return []runtime.Object{pod(app, "aaaaa", "node-a", change...), pod(app, "bbbbb", "node-b", change...)}
	}
	unready := func(p *corev1.Pod) { p.Status.Conditions[0].Status = corev1.ConditionFalse }
	needs := func(cpu string) func(*corev1.Pod) {
		return func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests = list(cpu, "128Mi") }
	}
	grace := func(s int64) func(*corev1.Pod) {
		return func(p *corev1.Pod) { p.Spec.TerminationGracePeriodSeconds = &s }
	}
	prodNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod", Labels: map[string]string{"kubernetes.io/metadata.name": "prod"}}}
	for name, tc := range map[string]struct {
		objs  []runtime.Object
		kind  string
		level Level
		side  model.Side
		text  string
	}{
		"a budget as large as the workload":   {append(two("web"), a, b, budget("web", 2, 2, 2, 0)), "budget-never", Blocks, model.SideWorkload, "never allows an eviction: minAvailable 2 needs 2 of 2 pods"},
		"a budget of a broken workload":       {[]runtime.Object{a, b, pod("web", "aaaaa", "node-a"), pod("web", "bbbbb", "node-b", unready), budget("web", 1, 1, 2, 0)}, "budget-broken", Blocks, model.SideUnclear, "only 1 of 2 pods are healthy"},
		"a budget that is used up":            {append(two("web"), a, b, budget("web", 1, 2, 2, 0)), "budget-full", Blocks, model.SideUnclear, "right now"},
		"two budgets for one pod":             {append(two("web"), a, b, budget("web", 1, 2, 2, 1), func() runtime.Object { o := budget("web", 1, 2, 2, 1); o.Name = "old"; return o }()), "budget-twice", Blocks, model.SideWorkload, "2 budgets select the pods of deployment/prod/web (old, web)"},
		"a budget smaller than what is stuck": {[]runtime.Object{a, node("node-b", func(n *corev1.Node) { n.Status.Allocatable = list("1", "8Gi") }), pod("big", "aaaaa", "node-a", needs("2")), pod("big", "bbbbb", "node-a", needs("2")), budget("big", 1, 2, 2, 1)}, "budget-runs-out", Blocks, model.SideUnclear, "allows 1 eviction(s), and 2 of its pods on node node-a fit on no other node"},
		"a pod without a controller":          {[]runtime.Object{a, b, pod("debug", "aaaaa", "node-a", func(p *corev1.Pod) { p.OwnerReferences = nil })}, "no-controller", Hurts, model.SideWorkload, "nothing makes it again"},
		"one replica":                         {[]runtime.Object{a, b, pod("web", "aaaaa", "node-a")}, "single-replica", Note, model.SideWorkload, "is down until the new pod is ready"},
		"an emptyDir":                         {append(two("web", withVolume(corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}, false)), a, b), "empty-dir", Note, model.SideWorkload, "--delete-emptydir-data"},
		"a hostPath it writes to":             {append(two("web", withVolume(corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/srv/data"}}, false)), a, b), "host-path", Hurts, model.SideWorkload, "/srv/data"},
		"a hostPath it reads":                 {append(two("web", withVolume(corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/etc/ssl"}}, true)), a, b), "host-path-read", Note, model.SideWorkload, "reads /etc/ssl"},
		"a local volume":                      {[]runtime.Object{a, b, pod("db", "aaaaa", "node-a", withVolume(claim("db"), false)), volume("db", "kubernetes.io/hostname", "node-a", corev1.PersistentVolumeSource{Local: &corev1.LocalVolumeSource{Path: "/mnt/disk"}})}, "local-volume", Hurts, model.SideUnclear, "exists on node node-a only"},
		"a volume of another zone":            {[]runtime.Object{node("node-a", func(n *corev1.Node) { n.Labels["zone"] = "1" }), node("node-b", func(n *corev1.Node) { n.Labels["zone"] = "2" }), pod("db", "aaaaa", "node-a", withVolume(claim("db"), false)), volume("db", "zone", "1", corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "disk"}})}, "no-other-node", Hurts, model.SideUnclear, "out of reach of its volume (1)"},
		"a long time to end":                  {append(two("web", grace(1200)), a, b), "long-termination", Note, model.SideWorkload, "20 minutes"},
		"hours to end":                        {append(two("web", grace(7200)), a, b), "long-termination", Hurts, model.SideWorkload, "Many upgrades do not wait that long"},
		"a finalizer":                         {append(two("web", func(p *corev1.Pod) { p.Finalizers = []string{"example.com/drain"} }), a, b), "pod-finalizer", Note, model.SideUnclear, "example.com/drain"},
		"a pod that does not end": {append(two("web"), a, b, pod("old", "ccccc", "node-a", func(p *corev1.Pod) {
			at := ago(time.Hour)
			p.DeletionTimestamp = &at
			p.Finalizers = []string{"example.com/x"}
		})), "pod-does-not-end", Blocks, model.SideUnclear, "should be gone since 60 minutes"},
		"one pod per node":                  {append(two("web", apart), a, b), "no-other-node", Hurts, model.SideUnclear, "a pod or port that it cannot share a node with (1)"},
		"a label that no other node has":    {[]runtime.Object{node("node-a", func(n *corev1.Node) { n.Labels["disk"] = "ssd" }), b, pod("web", "aaaaa", "node-a", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"disk": "ssd"} })}, "no-other-node", Hurts, model.SideUnclear, "other labels than it asks for (1)"},
		"no free room for one pod":          {[]runtime.Object{a, b, pod("big", "aaaaa", "node-a", needs("3")), pod("web", "bbbbb", "node-b", needs("2"))}, "no-other-node", Hurts, model.SideUnclear, "not enough free CPU"},
		"no free room for all pods":         {[]runtime.Object{a, b, pod("web", "aaaaa", "node-a", needs("1500m")), pod("api", "bbbbb", "node-a", needs("1500m")), pod("db", "ccccc", "node-b", needs("2"))}, "not-enough-room", Hurts, model.SideUnclear, "ask for 3.0 CPU, and the other nodes that could take them have 2.0 CPU left"},
		"the only node":                     {[]runtime.Object{a, pod("web", "aaaaa", "node-a")}, "only-node", Hurts, model.SidePlatform, "No other node is ready and open"},
		"a node that does not answer":       {append(two("web"), node("node-a", func(n *corev1.Node) { n.Status.Conditions[0].Status = corev1.ConditionUnknown }), b), "node-not-ready", Blocks, model.SidePlatform, "does not answer"},
		"a kubelet that is too old":         {append(two("web"), node("node-a", func(n *corev1.Node) { n.Status.NodeInfo.KubeletVersion = "v1.31.4" }), b), "kubelet-too-old", Hurts, model.SidePlatform, "An API server 1.35 supports kubelets that are at most 3 minor versions older"},
		"a webhook with one pod":            {[]runtime.Object{a, b, pod("guard", "aaaaa", "node-a"), service("guard"), hook("guard", "shop"), prodNS}, "webhook-one-node", Hurts, model.SideSetup, "has one pod behind Service prod/guard"},
		"a webhook that stops its own pods": {[]runtime.Object{a, b, pod("guard", "aaaaa", "node-a"), service("guard"), hook("guard", "prod"), prodNS}, "webhook-one-node", Hurts, model.SideSetup, "It matches its own pods too"},
		"a volume that hangs":               {append(two("web"), a, b, &storagev1.VolumeAttachment{ObjectMeta: metav1.ObjectMeta{Name: "va", DeletionTimestamp: func() *metav1.Time { x := ago(time.Hour); return &x }(), Finalizers: []string{"x"}}, Spec: storagev1.VolumeAttachmentSpec{Attacher: "disk", NodeName: "node-a", Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: func() *string { s := "pv-1"; return &s }()}}, Status: storagev1.VolumeAttachmentStatus{Attached: true, DetachError: &storagev1.VolumeError{Message: "still in use"}}}), "volume-stuck", Hurts, model.SideUnclear, "Volume pv-1 does not detach from node node-a since 60 minutes: still in use"},
	} {
		t.Run(name, func(t *testing.T) {
			res := run(t, Options{}, tc.objs...)
			inTheGuide(t, guide(t), res)
			f := find(res, tc.kind)
			if f == nil {
				t.Fatalf("no %s in %+v", tc.kind, res.Findings)
			}
			if f.Level != tc.level || f.Who.Side != tc.side || !strings.Contains(f.Text, tc.text) {
				t.Errorf("got %s, %s, %q\nwant %s, %s, %q", f.Level, f.Who.Side, f.Text, tc.level, tc.side, tc.text)
			}
			if f.Next == "" || len(f.Who.Reason) > 140 || !strings.HasSuffix(f.Who.Reason, ".") {
				t.Errorf("next %q, reason %q", f.Next, f.Who.Reason)
			}
		})
	}
}

// A healthy cluster has nothing that blocks or hurts.
func TestNothingToSay(t *testing.T) {
	yes := true
	socket := corev1.HostPathSocket
	agent := pod("agent", "aaaaa", "node-a", withVolume(corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/var/log"}}, false))
	agent.OwnerReferences = []metav1.OwnerReference{{Kind: "DaemonSet", Name: "agent", Controller: &yes}}
	static := pod("etcd", "aaaaa", "node-a")
	static.OwnerReferences, static.Annotations = nil, map[string]string{corev1.MirrorPodAnnotationKey: "x"}
	done := pod("once", "aaaaa", "node-a")
	done.OwnerReferences, done.Status.Phase = nil, corev1.PodSucceeded
	job := pod("batch", "aaaaa", "node-a")
	job.OwnerReferences, job.Finalizers = []metav1.OwnerReference{{Kind: "Job", Name: "batch", Controller: &yes}}, []string{jobFinalizer}
	going := pod("going", "aaaaa", "node-a")
	at := ago(30 * time.Second)
	going.DeletionTimestamp, going.Finalizers = &at, []string{"example.com/x"}
	res := run(t, Options{}, node("node-a"), node("node-b"), node("node-c"),
		pod("web", "aaaaa", "node-a", apart), pod("web", "bbbbb", "node-b", apart), budget("web", 1, 2, 2, 1),
		pod("ci", "aaaaa", "node-a", withVolume(corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/run/x", Type: &socket}}, false)), pod("ci", "bbbbb", "node-b"),
		budget("ci", 1, 2, 2, 1), pod("guard", "aaaaa", "node-a"), pod("guard", "bbbbb", "node-b"), budget("guard", 1, 2, 2, 1), service("guard"), hook("guard", "prod"),
		agent, static, done, job, going)
	if len(res.Findings) != 0 {
		t.Errorf("got %+v", res.Findings)
	}
	if res.PodsMoved != 8 {
		t.Errorf("%d pods move, want 8", res.PodsMoved)
	}
	var b bytes.Buffer
	res.Text(&b)
	if !strings.Contains(b.String(), "nothing was found that stops a drain or hurts") || !strings.Contains(b.String(), "never checked: ") {
		t.Error(b.String())
	}
}

// What another node or pool runs into is not part of the answer.
func TestOnlyTheAskedNodes(t *testing.T) {
	gpu := node("node-c", func(n *corev1.Node) { n.Labels["pool"] = "gpu" })
	objs := []runtime.Object{node("node-a"), node("node-b"), gpu, pod("solo", "aaaaa", "node-a"), pod("train", "bbbbb", "node-c")}
	for _, tc := range []struct {
		opt    Options
		target string
	}{{Options{Node: "node-c"}, "node/node-c"}, {Options{Selector: "pool=gpu"}, "nodes with pool=gpu"}} {
		res := run(t, tc.opt, objs...)
		if res.Target != tc.target || len(res.Nodes) != 1 || len(res.Findings) != 1 || res.Findings[0].Target.Name != "train" {
			t.Errorf("%+v: %+v", tc.opt, res)
		}
	}
	for _, opt := range []Options{{Node: "nope"}, {Selector: "pool=none"}, {Selector: "a=b=c"}, {To: "soon"}, {To: "1.30"}} {
		if _, err := Run(context.Background(), client(objs...), opt); !errors.Is(err, ErrInput) {
			t.Errorf("%+v: %v, want a wrong request", opt, err)
		}
	}
}

// A pod that may push others out is not stuck.
func TestPriorityMakesRoom(t *testing.T) {
	high := int32(1000)
	big := pod("big", "aaaaa", "node-a", func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Requests, p.Spec.Priority = list("3", "1Gi"), &high
	})
	low := pod("web", "bbbbb", "node-b", func(p *corev1.Pod) { p.Spec.Containers[0].Resources.Requests = list("2", "1Gi") })
	if f := find(run(t, Options{Node: "node-a"}, node("node-a"), node("node-b"), big, low), "no-other-node"); f == nil || f.Level != Note {
		t.Errorf("got %+v, want a note", f)
	}
}

const metrics = `# TYPE apiserver_requested_deprecated_apis gauge
apiserver_requested_deprecated_apis{group="flowcontrol.apiserver.k8s.io",removed_release="1.35",resource="flowschemas",subresource="",version="v1beta3"} 1
apiserver_requested_deprecated_apis{group="",removed_release="",resource="componentstatuses",subresource="",version="v1"} 1
apiserver_requested_deprecated_apis{group="x",removed_release="1.40",resource="things",subresource="",version="v1beta1"} 0
apiserver_request_total{code="200"} 7
`

func TestDeprecatedAPIs(t *testing.T) {
	give := func(s string, err error) func(context.Context) (io.ReadCloser, error) {
		return func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(s)), err }
	}
	res := run(t, Options{Metrics: give(metrics, nil)}, node("node-a"))
	if len(res.Findings) != 2 || res.Findings[0].Level != Hurts || !strings.Contains(res.Findings[0].Text, "flowcontrol.apiserver.k8s.io/v1beta3") || res.Findings[1].Level != Note {
		t.Errorf("got %+v", res.Findings)
	}
	if len(res.Unchecked) != 0 {
		t.Errorf("unchecked: %+v", res.Unchecked)
	}
	denied := apierrors.NewForbidden(schema.GroupResource{}, "", nil)
	res = run(t, Options{Metrics: func(context.Context) (io.ReadCloser, error) { return nil, denied }}, node("node-a"))
	if len(res.Findings) != 0 || len(res.Unchecked) != 1 || res.Unchecked[0].Reason != "no permission" {
		t.Errorf("got %+v", res)
	}
	// An old cluster gives a hint, and a client that writes the new version none.
	old := client(node("node-a"), func() runtime.Object {
		b := budget("web", 1, 2, 2, 1)
		at := ago(time.Hour)
		b.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "helm", APIVersion: "policy/v1beta1", Time: &at}, {Manager: "kubectl", APIVersion: "policy/v1", Time: &at}}
		return b
	}())
	old.Discovery().(*fakediscovery.FakeDiscovery).FakedServerVersion = &version.Info{GitVersion: "v1.24.3"}
	res, err := Run(context.Background(), old, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if f := find(res, "deprecated-api-hint"); f == nil || f.Level != Note || !strings.Contains(f.Text, `the client "helm"`) || strings.Contains(f.Text, "kubectl") {
		t.Errorf("got %+v", f)
	}
}

func deny(c *fake.Clientset, resources ...string) {
	for _, r := range resources {
		c.PrependReactor("*", r, func(a ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", nil)
		})
	}
}

func TestWhatMayNotBeRead(t *testing.T) {
	c := client(node("node-a"), node("node-b"), pod("web", "aaaaa", "node-a"), pod("web", "bbbbb", "node-b"))
	deny(c, "poddisruptionbudgets", "persistentvolumes", "volumeattachments", "validatingwebhookconfigurations")
	res, err := Run(context.Background(), c, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(res.Blind(Blocks), res.Blind(Hurts)); got != "[poddisruptionbudgets] [poddisruptionbudgets persistentvolumes volumeattachments admission webhooks]" {
		t.Errorf("blind: %s", got)
	}
	for _, r := range []string{"nodes", "pods"} {
		c := client(node("node-a"))
		deny(c, r)
		if _, err := Run(context.Background(), c, Options{Now: now}); err == nil || !strings.Contains(err.Error(), "may not list "+r) {
			t.Errorf("%s: %v", r, err)
		}
	}
}

// The names in the JSON are a promise, and the reads are few and only reads.
func TestShapeAndReads(t *testing.T) {
	c := client(node("node-a"), node("node-b"), pod("web", "aaaaa", "node-a"), pod("web", "bbbbb", "node-b"), budget("web", 2, 2, 2, 0))
	res, err := Run(context.Background(), c, Options{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(c.Actions()); n > 10 {
		t.Errorf("%d calls", n)
	}
	for _, a := range c.Actions() {
		if v := a.GetVerb(); v != "get" && v != "list" {
			t.Errorf("%s %s", v, a.GetResource().Resource)
		}
	}
	b, _ := json.Marshal(res)
	for _, k := range []string{`"target":"cluster"`, `"server_version":"v1.34.2"`, `"to_version":"1.35"`, `"nodes":["node-a","node-b"]`, `"pods_moved":2`,
		`"counts":{"blocks":1,"hurts":0,"notes":0}`, `"kind":"budget-never","level":"blocks"`, `"pods":["prod/web-6d4cf56db6-aaaaa","prod/web-6d4cf56db6-bbbbb"]`, `"unchecked":[`, `"not_covered":[`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("no %s in %s", k, b)
		}
	}
	var text, md bytes.Buffer
	res.Text(&text)
	res.Markdown(&md, func(s string) string { return s })
	for _, out := range []string{text.String(), md.String()} {
		if !strings.Contains(out, "pdb/prod/web") || !strings.Contains(out, "workload owner") || !strings.Contains(out, "metrics of the API server") {
			t.Error(out)
		}
	}
}

// The guide shows what the program really prints.
func TestGuideExample(t *testing.T) {
	data := withVolume(corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}, false)
	res := run(t, Options{}, node("node-a"), node("node-b"), node("node-c", func(n *corev1.Node) { n.Labels["disk"] = "ssd" }),
		pod("web", "aaaaa", "node-a", data), pod("web", "bbbbb", "node-b", data), budget("web", 2, 2, 2, 0),
		pod("api", "aaaaa", "node-a", data), pod("api", "bbbbb", "node-b", data),
		pod("search", "aaaaa", "node-c", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"disk": "ssd"} }),
		pod("guard", "aaaaa", "node-a"), service("guard"), hook("guard", "shop"))
	var b bytes.Buffer
	res.Text(&b)
	guide, err := os.ReadFile("../../docs/guide.md")
	if err != nil {
		t.Fatal(err)
	}
	if want := "```\n$ kubetective upgrade-check\n" + b.String() + "```\n"; !strings.Contains(string(guide), want) {
		t.Errorf("docs/guide.md does not show this:\n%s", want)
	}
	brief, _ := json.Marshal(res.Brief())
	if s := string(brief); strings.Contains(s, `"level":"note"`) || !strings.Contains(s, "2 workload(s) lose the content of an emptyDir: deployment/prod/api, deployment/prod/web") || !strings.Contains(s, `"kind":"budget-never"`) {
		t.Errorf("brief: %s", s)
	}
}

// Every kind is a name that a script can rely on, so the API docs list it.
func TestKindsAreDocumented(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	kinds := map[string]bool{}
	for _, m := range regexp.MustCompile(`Kind(?:: |, f\.(?:Text|Level) = )"([a-z]+(?:-[a-z]+)+)"`).FindAllStringSubmatch(read("findings.go")+read("webhooks.go")+read("room.go")+read("apis.go"), -1) {
		kinds[m[1]] = true
	}
	if len(kinds) != 30 {
		t.Fatalf("%d kinds: %v", len(kinds), kinds)
	}
	openapi, api := read("../../docs/openapi.yaml"), read("../../docs/api.md")
	for k := range kinds {
		if !regexp.MustCompile(`[\[ ]`+k+`[,\]]`).MatchString(openapi) || !strings.Contains(api, "`"+k+"`") {
			t.Errorf("%s is not in the API docs", k)
		}
		if !strings.Contains(read("../../docs/guide.md"), "| `"+k+"` | ") {
			t.Errorf("%s is not in the table of the guide", k)
		}
	}
}

// inTheGuide compares a finding with the table of the guide, so that the two cannot
// drift apart.
func inTheGuide(t *testing.T, guide string, r *Result) {
	t.Helper()
	for _, f := range r.Findings {
		m := regexp.MustCompile("\\| `" + f.Kind + "` \\| ([a-z, ]+) \\|").FindStringSubmatch(guide)
		if m == nil || !strings.Contains(m[1], string(f.Level)) {
			t.Errorf("%s has level %s, and the guide says %q", f.Kind, f.Level, m)
		}
	}
}

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	coordv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func resources(kv ...string) corev1.ResourceList {
	l := corev1.ResourceList{}
	for i := 0; i < len(kv); i += 2 {
		l[corev1.ResourceName(kv[i])] = resource.MustParse(kv[i+1])
	}
	return l
}

// goodNode is a node with nothing wrong. change breaks it.
func goodNode(name string, change func(*corev1.Node)) *corev1.Node {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: ago(48 * time.Hour), Labels: map[string]string{"kubernetes.io/hostname": name}}}
	n.Status.Capacity = resources("cpu", "4", "memory", "16Gi", "pods", "110")
	n.Status.Allocatable = resources("cpu", "3900m", "memory", "15Gi", "pods", "110")
	n.Status.NodeInfo = corev1.NodeSystemInfo{KubeletVersion: "v1.33.2", ContainerRuntimeVersion: "containerd://2.1.3"}
	for _, typ := range []corev1.NodeConditionType{"MemoryPressure", "DiskPressure", "PIDPressure"} {
		n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: typ, Status: "False", LastTransitionTime: ago(48 * time.Hour)})
	}
	n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: "Ready", Status: "True", Reason: "KubeletReady", Message: "kubelet is posting ready status", LastTransitionTime: ago(48 * time.Hour)})
	if change != nil {
		change(n)
	}
	return n
}

func readiness(status corev1.ConditionStatus, reason, message string) func(*corev1.Node) {
	return func(n *corev1.Node) {
		n.Status.Conditions[3] = corev1.NodeCondition{Type: "Ready", Status: status, Reason: reason, Message: message, LastTransitionTime: ago(6 * time.Minute)}
	}
}

func lease(node string, d time.Duration) *coordv1.Lease {
	at := metav1.NewMicroTime(testNow.Add(-d))
	return &coordv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: node, Namespace: "kube-node-lease"}, Spec: coordv1.LeaseSpec{RenewTime: &at}}
}

func nodeEvent(node, reason, msg string) *corev1.Event {
	return &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: node + "." + reason, Namespace: "default"}, InvolvedObject: corev1.ObjectReference{Kind: "Node", Name: node},
		Type: "Warning", Reason: reason, Message: msg, Count: 1, LastTimestamp: ago(3 * time.Minute)}
}

// attachment is a VolumeAttachment that change can break.
func attachment(volume, node string, change func(*storagev1.VolumeAttachment)) *storagev1.VolumeAttachment {
	a := &storagev1.VolumeAttachment{ObjectMeta: metav1.ObjectMeta{Name: "csi-" + volume + node, CreationTimestamp: ago(20 * time.Minute)},
		Spec: storagev1.VolumeAttachmentSpec{Attacher: "ebs.csi.aws.com", NodeName: node, Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: &volume}}}
	a.Status.Attached = true
	if change != nil {
		change(a)
	}
	return a
}

func csiNode(node string, limit int32) *storagev1.CSINode {
	return &storagev1.CSINode{ObjectMeta: metav1.ObjectMeta{Name: node}, Spec: storagev1.CSINodeSpec{Drivers: []storagev1.CSINodeDriver{
		{Name: "ebs.csi.aws.com", NodeID: "i-1", Allocatable: &storagev1.VolumeNodeResources{Count: &limit}}}}}
}

// copyOn is one more pod of a workload, on another node and of the same version.
func copyOn(node string, w workload) *corev1.Pod {
	for _, o := range w.objects() {
		if p, ok := o.(*corev1.Pod); ok {
			p.Name += "-" + node
			p.Spec.NodeName = node
			return p
		}
	}
	return nil
}

func nodeCluster(objs []runtime.Object, ws ...workload) *fake.Clientset {
	c := cluster(objs, ws...)
	c.Discovery().(*fakediscovery.FakeDiscovery).FakedServerVersion = &version.Info{Major: "1", Minor: "33", GitVersion: "v1.33.4"}
	return c
}

func diagnoseNode(t *testing.T, name string, objs []runtime.Object, ws ...workload) *api.InvestigationResult {
	t.Helper()
	res := diagnoseNodeOn(t, name, nodeCluster(objs, ws...))
	for _, o := range res.Observations {
		if o.Kind == "node.state" && (o.Resource != model.ResourceRef{Kind: "node", Name: name}) {
			t.Errorf("fact about %s", o.Resource)
		}
	}
	return res
}

func diagnoseNodeOn(t *testing.T, name string, c *fake.Clientset) *api.InvestigationResult {
	t.Helper()
	// Like the CLI: a node is in no namespace, whatever -n says.
	target, err := parseResourceRef("node/"+name, "prod")
	if err != nil {
		t.Fatal(err)
	}
	return investigateTarget(t, c, target)
}

func investigateTarget(t *testing.T, c *fake.Clientset, target model.ResourceRef) *api.InvestigationResult {
	t.Helper()
	req := &api.InvestigationRequest{Target: target, Window: api.Since(30 * time.Minute)}
	res, err := newEngine(k8scollect.New(c)).Investigate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	writeScenario(t, req, res)
	return res
}

func TestHealthyNodeHasNoCause(t *testing.T) {
	res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", nil), lease("node-a", 5*time.Second), csiNode("node-a", 25), attachment("pvc-1", "node-a", nil),
		nodeEvent("node-a", "Starting", "Starting kubelet.")}, healthy("api"))
	if len(res.Hypotheses) != 0 || res.Who != nil || res.Incident.Status != "INVESTIGATED" || len(res.EvidenceGaps) != 0 {
		t.Errorf("%+v, %+v, gaps %+v", res.Incident, res.Hypotheses, res.EvidenceGaps)
	}
	wantShort(t, res, "node/node-a: INVESTIGATED", "Nothing wrong was found.")
}

func TestNodeNotReady(t *testing.T) {
	for name, tc := range map[string]struct {
		change      func(*corev1.Node)
		more        []runtime.Object
		claim, next string
		who         string
	}{
		"kubelet silent": {readiness("Unknown", "NodeStatusUnknown", "Kubelet stopped posting node status."), []runtime.Object{lease("node-a", 6*time.Minute)},
			"its kubelet stopped answering", "check the machine, the kubelet and the network of node node-a. On the machine: journalctl -u kubelet", "The node does not answer"},
		"runtime": {readiness("False", "KubeletNotReady", "[container runtime is down, PLEG is not healthy: pleg was last seen active 5m0s ago; threshold is 3m0s]"), nil,
			"its container runtime does not answer", "check the container runtime on node node-a", "The kubelet itself says"},
		"cni": {readiness("False", "KubeletNotReady", "container runtime network not ready: NetworkReady=false reason:NetworkPluginNotReady message:Network plugin returns error: cni plugin not initialized"), []runtime.Object{lease("node-a", 4*time.Second)},
			"its network plugin (CNI) is not ready", "check the pod of the network plugin on node node-a", "The kubelet itself says"},
		"other": {readiness("False", "KubeletNotReady", "something new"), nil, "is not ready (KubeletNotReady)", "check the machine", "The kubelet itself says"},
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseNode(t, "node-a", append(tc.more, goodNode("node-a", tc.change)), healthy("api"))
			wantTop(t, res, model.CatNodeDown, tc.claim)
			wantWho(t, res.Who, model.SidePlatform, tc.who)
			wantShort(t, res, "NEXT: "+tc.next, "CHECK: kubectl get node node-a", "NOT CHECKED: the log of the kubelet and the host")
		})
	}
	t.Run("the last sign of life is a fact", func(t *testing.T) {
		res := diagnoseNode(t, "node-a", []runtime.Object{lease("node-a", 6*time.Minute), goodNode("node-a", readiness("Unknown", "NodeStatusUnknown", "Kubelet stopped posting node status."))})
		wantShort(t, res, "the kubelet last renewed its lease 6 minutes ago")
	})
	t.Run("a clock that is wrong makes no cause", func(t *testing.T) {
		if res := diagnoseNode(t, "node-a", []runtime.Object{lease("node-a", 10*time.Minute), goodNode("node-a", nil)}); len(res.Hypotheses) != 0 {
			t.Errorf("a ready node is blamed for its lease: %+v", res.Hypotheses)
		}
	})
}

func TestNodeNotUsable(t *testing.T) {
	taint := func(key, value string, effect corev1.TaintEffect) func(*corev1.Node) {
		return func(n *corev1.Node) {
			n.Spec.Taints = append(n.Spec.Taints, corev1.Taint{Key: key, Value: value, Effect: effect})
		}
	}
	gpus := func(has, offers string) func(*corev1.Node) {
		return func(n *corev1.Node) {
			n.Status.Capacity["nvidia.com/gpu"], n.Status.Allocatable["nvidia.com/gpu"] = resource.MustParse(has), resource.MustParse(offers)
		}
	}
	big := healthy("big")
	big.spec.Containers[0].Resources.Requests = resources("cpu", "3850m")
	for name, tc := range map[string]struct {
		change            func(*corev1.Node)
		more              []runtime.Object
		ws                []workload
		side              model.Side
		claim, fact, next string
	}{
		"cordoned": {func(n *corev1.Node) {
			n.Spec.Unschedulable = true
			at := ago(3 * time.Hour)
			n.ManagedFields = []metav1.ManagedFieldsEntry{
				{Manager: "kubectl-cordon", Time: &at, FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:unschedulable":{}}}`)},
				{Manager: "kubelet", Time: &metav1.Time{Time: testNow}, FieldsV1: metav1.NewFieldsV1(`{"f:status":{}}`)}}
			taint("node.kubernetes.io/unschedulable", "", "NoSchedule")(n)
		}, nil, []workload{healthy("api")}, model.SidePlatform, "Node node-a is cordoned", `the client "kubectl-cordon" set that 3 hours ago`, "find out why node node-a was cordoned. If the reason is gone: kubectl uncordon node-a"},
		"cloud controller": {taint("node.cloudprovider.kubernetes.io/uninitialized", "true", "NoSchedule"), nil, nil, model.SidePlatform,
			"the cloud controller has not set it up", "node.cloudprovider.kubernetes.io/uninitialized=true:NoSchedule", "check that the cloud controller manager runs"},
		"autoscaler":    {taint("ToBeDeletedByClusterAutoscaler", "1767100000", "NoSchedule"), nil, nil, model.SidePlatform, "the cluster autoscaler is removing it", "set by the cluster autoscaler", "wait for the autoscaler"},
		"one GPU gone":  {gpus("8", "7"), nil, nil, model.SidePlatform, "Node node-a offers only 7 of its 8 nvidia.com/gpu", "capacity 8, allocatable 7", "check the device plugin for nvidia.com/gpu"},
		"all GPUs gone": {gpus("8", "0"), nil, nil, model.SidePlatform, "offers none of its 8 nvidia.com/gpu", "allocatable 0", "check the device plugin for nvidia.com/gpu"},
		"kubelet newer": {func(n *corev1.Node) { n.Status.NodeInfo.KubeletVersion = "v1.34.0" }, nil, nil, model.SidePlatform, "is newer than the API server (v1.34.0 and v1.33.4)", "kubelet v1.34.0, API server v1.33.4", "update the control plane first"},
		"kubelet old":   {func(n *corev1.Node) { n.Status.NodeInfo.KubeletVersion = "v1.29.9-gke.12" }, nil, nil, model.SidePlatform, "is too old for the API server", "at most 3 minor versions older", "update the kubelet of node node-a"},
		"full":          {nil, nil, []workload{big}, model.SideUnclear, "Node node-a is full: its pods ask for 98% of its CPU", "requested CPU: 3850m of 3900m", "add a node, or lower the requests"},
		"max pods":      {func(n *corev1.Node) { n.Status.Allocatable["pods"] = resource.MustParse("1") }, nil, []workload{healthy("api")}, model.SideUnclear, "it runs 1 pods, and 1 is its maximum", "pods: 1 of 1", "add a node"},
		"volume limit": {nil, []runtime.Object{csiNode("node-a", 2), attachment("pvc-1", "node-a", nil), attachment("pvc-2", "node-a", nil), attachment("pvc-3", "node-b", nil)}, nil,
			model.SideUnclear, "it holds 2 volumes of the driver ebs.csi.aws.com, and 2 is the maximum", "2 of 2", "add a node"},
		"system out of memory": {nil, []runtime.Object{nodeEvent("node-a", "SystemOOM", "System OOM encountered, victim process: java, pid: 4242")}, nil, model.SideUnclear, "Node node-a ran out of memory", "victim process: java", "give the pods on node node-a memory requests that fit"},
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseNode(t, "node-a", append(tc.more, goodNode("node-a", tc.change), lease("node-a", time.Second)), tc.ws...)
			cat := model.CatNodeUnusable
			if name == "system out of memory" {
				cat = model.CatNode
			}
			wantTop(t, res, cat, tc.claim)
			if len(res.Hypotheses) != 1 {
				t.Errorf("%d causes: %+v", len(res.Hypotheses), res.Hypotheses)
			}
			wantWho(t, res.Who, tc.side, "")
			wantShort(t, res, tc.fact, "NEXT: "+tc.next, "CHECK: kubectl get node node-a", "the log of the kubelet and the host")
		})
	}
}

// A node that lost a device from its capacity too shows nothing by itself. Only the
// pods that hold it do.
func TestDeviceThatTheNodeNoLongerLists(t *testing.T) {
	const gpu = "nvidia.com/gpu"
	train := healthy("train")
	train.spec.Containers[0].Resources = corev1.ResourceRequirements{Limits: resources(gpu, "2"), Requests: resources(gpu, "2")}
	lists := func(n string) func(*corev1.Node) {
		return func(node *corev1.Node) {
			if n != "" {
				node.Status.Capacity[gpu], node.Status.Allocatable[gpu] = resource.MustParse(n), resource.MustParse(n)
			}
		}
	}
	for name, tc := range map[string]struct {
		has, fact string
	}{"capacity 0": {"0", "the node lists nvidia.com/gpu with capacity 0"}, "not in the list": {"", "the node does not list nvidia.com/gpu"}} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", lists(tc.has)), lease("node-a", time.Second)}, train)
			wantTop(t, res, model.CatNodeUnusable, "Pods on node node-a ask for 2 nvidia.com/gpu, and the node lists none")
			wantWho(t, res.Who, model.SidePlatform, "")
			wantShort(t, res, tc.fact, "NEXT: find out why node node-a does not list nvidia.com/gpu")
			if b, _ := json.Marshal(res.Evidence); strings.Contains(string(b), "plugin calls it healthy") {
				t.Errorf("guesses the reason: %s", b)
			}
		})
	}
	for name, tc := range map[string]struct {
		has string
		w   workload
	}{"nobody asks": {"0", healthy("api")}, "enough of them": {"8", train}} {
		t.Run(name, func(t *testing.T) {
			if res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", lists(tc.has)), lease("node-a", time.Second)}, tc.w); len(res.Hypotheses) != 0 {
				t.Errorf("a cause: %+v", res.Hypotheses[0].Claim)
			}
		})
	}
}

// Settings that many good nodes have must not read as a fault.
func TestNormalNodeSettingsAreNoCause(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*corev1.Node)
		note   string
	}{
		"control plane": {func(n *corev1.Node) {
			n.Spec.Taints = []corev1.Taint{{Key: "node-role.kubernetes.io/control-plane", Effect: "NoSchedule"}}
		}, "set by the installer of the cluster"},
		"own pool": {func(n *corev1.Node) {
			n.Spec.Taints = []corev1.Taint{{Key: "dedicated", Value: "batch", Effect: "NoSchedule"}}
		}, "node/node-a has the taint dedicated=batch:NoSchedule, so only pods with a toleration for it run there. It is set by somebody in this cluster. Kubernetes does not record who."},
		"three versions older": {func(n *corev1.Node) { n.Status.NodeInfo.KubeletVersion = "v1.30.1" }, "Nothing wrong was found."},
		"all GPUs there": {func(n *corev1.Node) {
			n.Status.Capacity["nvidia.com/gpu"], n.Status.Allocatable["nvidia.com/gpu"] = resource.MustParse("8"), resource.MustParse("8")
		}, "Nothing wrong was found."},
		"huge pages and disk": {func(n *corev1.Node) {
			n.Status.Capacity["ephemeral-storage"], n.Status.Allocatable["ephemeral-storage"] = resource.MustParse("100Gi"), resource.MustParse("90Gi")
			n.Status.Capacity["hugepages-2Mi"], n.Status.Allocatable["hugepages-2Mi"] = resource.MustParse("0"), resource.MustParse("0")
		}, "Nothing wrong was found."},
		"unknown version": {func(n *corev1.Node) { n.Status.NodeInfo.KubeletVersion = "" }, "Nothing wrong was found."},
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", tc.change), lease("node-a", time.Second)}, healthy("api"))
			if len(res.Hypotheses) != 0 {
				t.Errorf("blamed: %+v", res.Hypotheses)
			}
			wantShort(t, res, tc.note)
		})
	}
}

func TestVolumesThatHangAtANode(t *testing.T) {
	failed := func(a *storagev1.VolumeAttachment) {
		a.Status = storagev1.VolumeAttachmentStatus{AttachError: &storagev1.VolumeError{Time: ago(time.Minute), Message: "rpc error: code = Internal desc = the volume is in another zone"}}
	}
	leaving := func(d time.Duration) func(*storagev1.VolumeAttachment) {
		return func(a *storagev1.VolumeAttachment) {
			at := ago(d)
			a.DeletionTimestamp, a.Finalizers = &at, []string{"external-attacher/ebs-csi-aws-com"}
		}
	}
	res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", nil), attachment("pvc-1", "node-a", failed)})
	wantTop(t, res, model.CatVolumeAttach, "Volume pvc-1 cannot be attached to node node-a")
	wantWho(t, res.Who, model.SideUnclear, "")
	wantShort(t, res, "the volume is in another zone", "NEXT: read the log of the CSI controller for volume pvc-1", "CHECK: kubectl get node node-a")

	t.Run("stuck detach", func(t *testing.T) {
		res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", nil), attachment("pvc-1", "node-a", leaving(25*time.Minute))})
		wantTop(t, res, model.CatVolumeAttach, "Volume pvc-1 does not detach from node node-a")
		wantShort(t, res, "being deleted for 25 minutes", "find the pod on node node-a that still uses volume pvc-1")
	})

	// A detach takes a moment, and the volume of another node says nothing about this one.
	res = diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", nil), attachment("pvc-1", "node-a", leaving(time.Minute)), attachment("pvc-2", "node-b", failed)})
	if len(res.Hypotheses) != 0 {
		t.Errorf("blamed: %+v", res.Hypotheses)
	}
}

func TestPodsThatFailOnOneNodeOnly(t *testing.T) {
	good := []runtime.Object{goodNode("node-a", nil), goodNode("node-b", nil)}
	t.Run("two workloads", func(t *testing.T) {
		two := append(good, copyOn("node-b", healthy("a")), copyOn("node-b", healthy("b")))
		res := diagnoseNode(t, "node-a", two, crashing("a"), crashing("b"))
		wantTop(t, res, model.CatNodeUnusable, "Pods of 2 workloads fail only on node node-a")
		wantWho(t, res.Who, model.SideUnclear, "was not recorded")
		wantShort(t, res, "prod/a-abc12-x1 (CrashLoopBackOff)", "NEXT: compare node node-a with another one")
	})

	for name, tc := range map[string]struct {
		objs []runtime.Object
		ws   []workload
	}{
		"one workload":         {append(good, copyOn("node-b", healthy("a"))), []workload{crashing("a"), healthy("b")}},
		"they fail everywhere": {append(good, copyOn("node-b", crashing("a")), copyOn("node-b", crashing("b"))), []workload{crashing("a"), crashing("b")}},
		"nothing to compare":   {good, []workload{crashing("a"), crashing("b")}},
		"another version": {append(good, func() []runtime.Object {
			var out []runtime.Object
			for _, n := range []string{"a", "b"} {
				p := copyOn("node-b", healthy(n))
				p.Labels["pod-template-hash"], p.OwnerReferences[0].Name = "old99", n+"-old99"
				out = append(out, p)
			}
			return out
		}()...), []workload{crashing("a"), crashing("b")}},
	} {
		t.Run(name, func(t *testing.T) {
			if res := diagnoseNode(t, "node-a", tc.objs, tc.ws...); len(res.Hypotheses) != 0 {
				t.Errorf("the node is blamed: %+v", res.Hypotheses)
			}
		})
	}
}

// The budget says why a drain hangs, and the cordon alone does not.
func TestCordonedNodeWithABudget(t *testing.T) {
	one := intstr.FromInt32(1)
	pdb := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
		Spec:   policyv1.PodDisruptionBudgetSpec{MinAvailable: &one, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}}},
		Status: policyv1.PodDisruptionBudgetStatus{ExpectedPods: 1, CurrentHealthy: 1, DesiredHealthy: 1}}
	res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", func(n *corev1.Node) { n.Spec.Unschedulable = true }), pdb}, healthy("api"))
	wantTop(t, res, model.CatDrain, "The drain of node node-a cannot finish")
	wantWho(t, res.Who, model.SideSetup, "PodDisruptionBudget api")
}

// The eviction API refuses these too, and their numbers alone do not say why.
func TestCordonedNodeWithABudgetThatDoesNotCount(t *testing.T) {
	one := intstr.FromInt32(1)
	budget := func(change func(*policyv1.PodDisruptionBudget)) *policyv1.PodDisruptionBudget {
		b := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "prod"},
			Spec: policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "api"}}}}
		change(b)
		return b
	}
	for want, b := range map[string]*policyv1.PodDisruptionBudget{
		"because it counts only pods of a controller": budget(func(b *policyv1.PodDisruptionBudget) { b.Status.CurrentHealthy = 1 }),
		"because it has not counted its pods since": budget(func(b *policyv1.PodDisruptionBudget) {
			b.Generation = 2
			b.Status = policyv1.PodDisruptionBudgetStatus{ObservedGeneration: 1, ExpectedPods: 1, CurrentHealthy: 1, DisruptionsAllowed: 1}
		}),
		"because it cannot count its pods": budget(func(b *policyv1.PodDisruptionBudget) {
			b.Status.Conditions = []metav1.Condition{{Type: policyv1.DisruptionAllowedCondition, Status: metav1.ConditionFalse, Reason: policyv1.SyncFailedReason, Message: "found no controllers for pod"}}
		}),
	} {
		res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", func(n *corev1.Node) { n.Spec.Unschedulable = true }), b}, healthy("api"))
		wantTop(t, res, model.CatDrain, "The drain of node node-a cannot finish: PodDisruptionBudget api allows no eviction, "+want)
	}
	// A budget that has no pod on the node holds nothing up.
	other := budget(func(b *policyv1.PodDisruptionBudget) { b.Spec.Selector.MatchLabels["app"] = "other" })
	res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", func(n *corev1.Node) { n.Spec.Unschedulable = true }), other}, healthy("api"))
	wantTop(t, res, model.CatNodeUnusable, "is cordoned")
}

// "Nothing is wrong" would be wrong while something is only too young to judge.
func TestNodeSaysWhatIsTooYoung(t *testing.T) {
	young := brokenImage("api")
	young.age = 20 * time.Second
	at := ago(time.Minute)
	going := attachment("pvc-1", "node-a", func(a *storagev1.VolumeAttachment) {
		a.DeletionTimestamp, a.Finalizers = &at, []string{"external-attacher/ebs-csi-aws-com"}
	})
	res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", nil), going}, young)
	if len(res.Hypotheses) != 0 {
		t.Errorf("blamed: %+v", res.Hypotheses)
	}
	wantShort(t, res, "NOT CHECKED: 1 pod(s) that are too young to judge, 1 volume(s) that are still detaching")
	gaps := fmt.Sprint(res.EvidenceGaps)
	for _, want := range []string{"the pods prod/", "are not ready. They were made less than 60 seconds ago, or their probes give them more time to start", "the volumes pvc-1 are still detaching"} {
		if !strings.Contains(gaps, want) {
			t.Errorf("no %q in %s", want, gaps)
		}
	}
	if gaps := fmt.Sprint(diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", nil)}, healthy("api")).EvidenceGaps); strings.Contains(gaps, "too early") {
		t.Error(gaps)
	}
}

func TestVirtualNodeHasNoOldKubelet(t *testing.T) {
	for _, change := range []func(*corev1.Node){
		func(n *corev1.Node) {
			n.Labels["type"], n.Status.NodeInfo.KubeletVersion = "virtual-kubelet", "v1.20.0"
		},
		func(n *corev1.Node) { n.Status.NodeInfo.KubeletVersion = "v1.20.0-vk-azure-aci-1.6.2" },
	} {
		if res := diagnoseNode(t, "node-a", []runtime.Object{goodNode("node-a", change)}); len(res.Hypotheses) != 0 {
			t.Errorf("blamed: %+v", res.Hypotheses)
		}
	}
}

func TestNodeThatCannotBeRead(t *testing.T) {
	c := nodeCluster([]runtime.Object{goodNode("node-a", nil)}, healthy("api"))
	refuse(c, func(_, resource, _ string) bool { return resource == "nodes" })
	res := diagnoseNodeOn(t, "node-a", c)
	if res.Incident.Status != model.StatusNoData || len(res.EvidenceGaps) != 1 {
		t.Errorf("%+v, gaps %+v", res.Incident, res.EvidenceGaps)
	}
	c = nodeCluster([]runtime.Object{goodNode("node-a", readiness("Unknown", "NodeStatusUnknown", "Kubelet stopped posting node status."))}, healthy("api"))
	refuse(c, func(_, resource, _ string) bool {
		return resource == "leases" || resource == "volumeattachments" || resource == "csinodes"
	})
	res = diagnoseNodeOn(t, "node-a", c)
	wantTop(t, res, model.CatNodeDown, "stopped answering")
	wantShort(t, res, "leases", "volumeattachments")

	res = diagnoseNodeOn(t, "node-x", nodeCluster([]runtime.Object{goodNode("node-a", nil)}))
	wantShort(t, res, "node/node-x does not exist. Did you mean node/node-a?")
}

// A pod that is broken because of its node leads to the investigation of the node.
func TestPodPointsToItsNode(t *testing.T) {
	for _, tc := range []struct {
		node *corev1.Node
		w    workload
	}{
		{goodNode("node-a", readiness("Unknown", "NodeStatusUnknown", "Kubelet stopped posting node status.")), notReady("api", nil)},
		{goodNode("node-a", func(n *corev1.Node) { n.Status.Conditions[1].Status = "True" }), notReady("api", nil)},
	} {
		res := diagnose(t, cluster([]runtime.Object{tc.node}, tc.w), "deployment", "api")
		wantShort(t, res, "Look closer with kubetective investigate node/node-a")
	}
}

func TestNodeInvestigationReadsLittle(t *testing.T) {
	var objs []runtime.Object
	for i := range 5 {
		objs = append(objs, copyOn(fmt.Sprintf("node-%d", i), healthy("a")))
	}
	c := nodeCluster(append(objs, goodNode("node-a", nil)), healthy("a"), healthy("b"))
	c.ClearActions()
	diagnoseNodeOn(t, "node-a", c)
	n := 0
	for _, a := range c.Actions() {
		n++
		if a.GetResource().Resource == "nodes" && a.GetSubresource() != "" {
			t.Errorf("reads nodes/%s", a.GetSubresource())
		}
	}
	if n > 12 {
		t.Errorf("%d calls for a node without a problem", n)
	}
}

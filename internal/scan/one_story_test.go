package scan

import (
	"fmt"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

const lowMemory = "The node was low on resource: memory. Threshold quantity: 100Mi, available: 60Mi. Container app was using %s, request is 0, has larger consumption of memory. "

func pressedNode(status corev1.ConditionStatus) *corev1.Node {
	n := node("node-a", "eu-a", "big", true)
	n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeMemoryPressure, Status: status, LastTransitionTime: ago(5 * time.Minute)})
	return n
}

// A node that evicts pods has one line, or one group, and never both.
func TestOneStoryAboutANodeThatEvicts(t *testing.T) {
	once := func(names ...string) (out []runtime.Object) {
		for _, n := range names {
			out = append(out, losing(n, fmt.Sprintf(lowMemory, "20Mi"), time.Minute, 1)...)
		}
		return append(out, losing("leak", fmt.Sprintf(lowMemory, "14Gi"), time.Minute, 1)...)
	}
	const evictedLine, nowLine, eater = "node node-a evicted pods of", "node node-a reports MemoryPressure now", "The kubelet names deployment/prod/leak (Container app was using 14Gi"
	for name, c := range map[string]struct {
		objs         []runtime.Object
		evicted, now int
		items        int
	}{
		"the pressure is over": {append(once("a", "b", "c"), pressedNode(corev1.ConditionFalse)), 1, 0, 0},
		"it still has it":      {append(once("a", "b", "c"), pressedNode(corev1.ConditionTrue)), 0, 1, 0},
		"it still has it, two": {append(once("a"), pressedNode(corev1.ConditionTrue)), 0, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := scanObjects(t, Options{}, c.objs...)
			s := textOf(r)
			if len(r.Items) != c.items || strings.Count(s, evictedLine) != c.evicted || strings.Count(s, nowLine) != c.now || strings.Count(s, eater) != 1 {
				t.Errorf("%s", s)
			}
		})
	}
}

// The line says that the work goes on without the pods, so a workload in a loop is not in it.
func TestALoopIsNotInTheLineOfItsNode(t *testing.T) {
	objs := append(losing("loop", fmt.Sprintf(lowMemory, "20Mi"), 5*time.Minute, 4), losing("once", fmt.Sprintf(lowMemory, "20Mi"), time.Minute, 1)...)
	r := scanObjects(t, Options{}, append(objs, pressedNode(corev1.ConditionTrue))...)
	if s := textOf(r); len(r.Items) != 1 || !strings.Contains(s, "and pods of 1 workload(s) ended there: deployment/prod/once.") {
		t.Errorf("%s", s)
	}
}

// The pods of a StatefulSet are gone when a scan looks, and the events still name the node.
func TestEvictionsOfPodsThatAreGone(t *testing.T) {
	for message, want := range map[string]bool{fmt.Sprintf(lowMemory, "20Mi"): true, `Usage of EmptyDir volume "tmp" exceeds the limit "10Mi". `: false} {
		objs := append(losing("a", fmt.Sprintf(lowMemory, "20Mi"), time.Minute, 1), losing("b", fmt.Sprintf(lowMemory, "20Mi"), time.Minute, 1)...)
		for _, o := range kubeletOnly(setWith(2*time.Minute, 2*time.Minute, 1, message)) {
			if e, ok := o.(*corev1.Event); ok {
				e.Source.Host = "node-a"
			}
			objs = append(objs, o)
		}
		if s := textOf(scanObjects(t, Options{}, objs...)); strings.Contains(s, "node node-a evicted pods of 3 workloads (memory), the last one 2 minutes ago: deployment/prod/a, deployment/prod/b, statefulset/prod/db") != want {
			t.Errorf("%s", s)
		}
	}
}

// A workflow is done when its pod ends with 0. Only a workload without an end is not.
func TestAWorkflowPodThatEndsWithZero(t *testing.T) {
	for kind, want := range map[string]int{"Workflow": 0, "ReplicationController": 1} {
		p := pod("flow-1", owner(kind, "flow"), evicted(2*time.Minute))
		p.Status.Phase = corev1.PodSucceeded
		if r := scanObjects(t, Options{}, p); len(r.Items) != want {
			t.Errorf("%s: %s", kind, textOf(r))
		}
	}
}

func TestOneStoryWithAGroup(t *testing.T) {
	objs := fleet()
	for i, o := range objs {
		if n, ok := o.(*corev1.Node); ok && n.Name == "node-7" {
			n = n.DeepCopy()
			n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionTrue, LastTransitionTime: ago(40 * time.Minute)})
			objs[i] = n
		}
	}
	by := map[string]*api.InvestigationResult{}
	add := func(name, uses string, n int, claim string) {
		for _, o := range losing(name, fmt.Sprintf(lowMemory, uses), 5*time.Minute, n) {
			if p, ok := o.(*corev1.Pod); ok {
				if p.Spec.NodeName = "node-7"; p.Status.Phase == corev1.PodRunning {
					p.Spec.NodeName = "node-1"
				}
				by[p.Name] = verdict(model.SevHigh, 0.9, model.CatNode, claim)
			}
			objs = append(objs, o)
		}
	}
	for _, n := range []string{"a", "b", "c", "d"} {
		add(n, "20Mi", 4, "Node ran out of memory and evicted the pod")
	}
	// The pods that are up there now are next. They are no sign that the node is fine.
	for _, o := range objs {
		if p, ok := o.(*corev1.Pod); ok && strings.HasSuffix(p.Name, "-now") {
			p.Spec.NodeName = "node-7"
		}
	}
	add("fine", "20Mi", 1, "")
	add("leak", "14Gi", 4, "Node ran out of memory and evicted the pod, which used much more than it asked for")
	r := newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{Max: 50})
	s := textOf(r)
	if len(r.Items) != 5 || len(r.Groups) != 1 || r.Groups[0].ID != "node/node-7" || len(r.Groups[0].Workloads) != 4 || r.Groups[0].Counts.Healthy != 4 || strings.Contains(strings.Join(r.Groups[0].Workloads, " "), "leak") {
		t.Fatalf("groups %s\n%s", groupsOf(r), s)
	}
	if strings.Count(s, "node node-7 evicted pods of 6 workloads") != 1 || strings.Count(s, "reports MemoryPressure now") != 1 || strings.Count(s, "The kubelet names deployment/prod/leak") != 1 {
		t.Errorf("%s", s)
	}
}

// Losses that only events tell about are broken in a group too, unless the pods end by
// themselves.
func TestLossesCountInGroups(t *testing.T) {
	all := func(objs []runtime.Object) []runtime.Object { return objs }
	for name, c := range map[string]struct {
		message string
		want    int
		events  func([]runtime.Object) []runtime.Object
	}{
		"evicted by the node":               {fmt.Sprintf(lowMemory, "20Mi"), 5, all},
		"evicted, only the kubelet says so": {fmt.Sprintf(lowMemory, "20Mi"), 5, kubeletOnly},
		"own limit, only the kubelet":       {`Usage of EmptyDir volume "tmp" exceeds the limit "10Mi". `, 4, kubeletOnly},
		"its own limit":                     {`Usage of EmptyDir volume "tmp" exceeds the limit "10Mi". `, 4, all},
		"it fills the node":                 {fmt.Sprintf(lowMemory, "14Gi"), 4, all},
	} {
		t.Run(name, func(t *testing.T) {
			objs := fleet()
			for i := range 4 {
				n := fmt.Sprintf("bad-%d", i)
				objs = append(objs, pod(n, of(n), on("node-7"), notReadySince(10*time.Minute)))
			}
			for _, o := range c.events(setWith(29*time.Minute, 75*time.Second, 20, c.message)) {
				if e, ok := o.(*corev1.Event); ok {
					e.Source.Host = "node-7"
				}
				if p, ok := o.(*corev1.Pod); ok {
					p.Spec.NodeName = "node-1"
				}
				objs = append(objs, o)
			}
			r := newWorld(t, objs).scan(t, &verdicts{}, Options{Max: 50})
			if len(r.Items) != 5 || len(r.Groups) != 1 || r.Groups[0].ID != "node/node-7" || len(r.Groups[0].Workloads) != c.want {
				t.Errorf("groups %s\n%s", groupsOf(r), textOf(r))
			}
		})
	}
}

// A Job that tries in vain is broken in a group, and one with tries left is not.
func TestJobsInVainCountInGroups(t *testing.T) {
	for tries, want := range map[int]int{3: 5, 1: 4} {
		objs := fleet()
		for i := range 4 {
			n := fmt.Sprintf("bad-%d", i)
			objs = append(objs, pod(n, of(n), on("node-7"), notReadySince(10*time.Minute)))
		}
		objs = append(objs, triesOnNode("import", "node-7", tries)...)
		r := newWorld(t, objs).scan(t, &verdicts{}, Options{Max: 50})
		if len(r.Groups) != 1 || len(r.Groups[0].Workloads) != want || len(r.Items) != want {
			t.Errorf("%d tries: groups %s\n%s", tries, groupsOf(r), textOf(r))
		}
	}
}

func triesOnNode(name, node string, n int) []runtime.Object {
	limit := int32(100)
	objs := []runtime.Object{&batchv1.Job{ObjectMeta: meta(name, time.Hour), Spec: batchv1.JobSpec{BackoffLimit: &limit}, Status: batchv1.JobStatus{Failed: int32(n), Active: 1}}}
	for i := range n {
		at := time.Duration(i+1) * time.Minute
		objs = append(objs, pod(fmt.Sprintf("%s-%d", name, i), owner("Job", name), on(node), func(p *corev1.Pod) {
			p.CreationTimestamp = ago(at + 30*time.Second)
			p.Status = corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(at)}}}}}
		}))
	}
	return objs
}

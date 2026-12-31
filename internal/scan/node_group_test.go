package scan

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// probeFails is a verdict that blames the workload, for a pod on a node.
func probeFails(name, node string) *api.InvestigationResult {
	r := verdict(model.SevHigh, 0.9, model.CatProbe, "Readiness probe fails")
	r.Who = &model.Who{Side: model.SideWorkload, Reason: "Nothing listens at the port."}
	r.Observations = []model.Observation{{Kind: "pod.state", Resource: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: name}, Payload: map[string]any{"node": node}}}
	return r
}

func diskFull(node string) *api.InvestigationResult {
	r := verdict(model.SevHigh, 0.9, model.CatStorage, "The disk of node "+node+" is full. The application writes to the emptyDir volume tmp, which is on that disk")
	r.Who = &model.Who{Side: model.SideUnclear, Reason: "This pod or any other one on the node can have filled the disk."}
	return r
}

// A scan has two ways to see that broken workloads share a node: a comparison with
// the healthy ones, and the same symptom. The reader gets one answer.
func TestOneAnswerForWorkloadsOnOneNode(t *testing.T) {
	const note = "the same symptom on one node"
	for name, c := range map[string]struct {
		nodes  []string // of the broken pods
		down   bool
		groups string
		notes  int
		side   model.Side
		reason string
	}{
		"a group says it":              {[]string{"node-7", "node-7", "node-7", "node-7"}, false, "node/node-7 comparison 4/4 4/36 bad-0,bad-1,bad-2,bad-3", 0, model.SideUnclear, "4 broken workloads share the node node-7"},
		"the group knows who":          {[]string{"node-7", "node-7", "node-7"}, true, "node/node-7 comparison 3/3 4/36 bad-0,bad-1,bad-2", 0, model.SidePlatform, "The node is not ready."},
		"too few for a group":          {[]string{"node-7", "node-7"}, false, "", 1, model.SideUnclear, "2 workloads on node node-7 have the same symptom"},
		"the zone is the answer":       {[]string{"node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0"}, false, "zone/eu-a comparison 19/19 12/36", 0, model.SideUnclear, "19 broken workloads share the zone eu-a"},
		"different nodes are a chance": {[]string{"node-0", "node-3"}, false, "", 0, model.SideWorkload, "Nothing listens"},
	} {
		t.Run(name, func(t *testing.T) {
			objs, by := fleet(), map[string]*api.InvestigationResult{}
			for _, o := range objs {
				if n, ok := o.(*corev1.Node); ok && c.down && n.Name == c.nodes[0] {
					n.Status.Conditions[0].Status = corev1.ConditionUnknown
				}
			}
			for i, at := range c.nodes {
				n := fmt.Sprintf("bad-%d", i)
				objs, by[n] = append(objs, pod(n, of(n), on(at), crashing)), probeFails(n, at)
			}
			res := newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{Max: 50})
			if got := groupsOf(res); !strings.HasPrefix(got, c.groups) || c.groups == "" && got != "" {
				t.Errorf("groups %s", got)
			}
			if n := strings.Count(strings.Join(res.Notes, "\n"), note); n != c.notes {
				t.Errorf("%d notes: %q", n, res.Notes)
			}
			if c.notes > 0 && !strings.Contains(res.Notes[0], "kubetective investigate node/node-7") {
				t.Errorf("no command: %q", res.Notes)
			}
			for _, it := range res.Items {
				if it.Who.Side != c.side || !strings.Contains(it.Who.Reason, c.reason) {
					t.Errorf("%s: %+v", it.Target, it.Who)
				}
			}
			for _, g := range res.Groups {
				if g.Who.Side == model.SideWorkload {
					t.Errorf("a common trait blames a workload: %+v", g.Who)
				}
			}
		})
	}
}

// A workload with a fact of its own keeps its owner, also next to a group.
func TestOwnReasonStaysNextToAGroup(t *testing.T) {
	objs, by := fleet(), map[string]*api.InvestigationResult{}
	for i := range 5 {
		n := fmt.Sprintf("bad-%d", i)
		objs, by[n] = append(objs, pod(n, of(n), on("node-7"), crashing)), probeFails(n, "node-7")
	}
	own := verdict(model.SevHigh, 0.9, model.CatMissingConfig, "Missing ConfigMap a")
	own.Who = &model.Who{Side: model.SideWorkload, Reason: "The ConfigMap a is missing."}
	by["bad-0"] = own
	res := newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{Max: 50})
	for _, it := range res.Items {
		want := model.SideUnclear
		if it.Target.Name == "bad-0" {
			want = model.SideWorkload
		}
		if it.Who.Side != want {
			t.Errorf("%s: %+v", it.Target, it.Who)
		}
	}
}

// Two workloads whose own facts name the disk of a node are one group about it.
func TestAFullDiskOfANode(t *testing.T) {
	objs, by := fleet(), map[string]*api.InvestigationResult{"bad-0": diskFull("node-7"), "bad-1": diskFull("node-7")}
	objs = append(objs, pod("bad-0", of("bad-0"), on("node-7"), crashing), pod("bad-1", of("bad-1"), on("node-7"), crashing))
	res := newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{})
	if got := groupsOf(res); got != "node/node-7 verdict 2/2 4/36 bad-0,bad-1" {
		t.Fatalf("groups %s", got)
	}
	g := res.Groups[0]
	if g.Facts[0] != "the facts of 2 of these workloads say: the disk of node node-7 is full" || g.Next != "look at the node: kubetective investigate node/node-7" || g.Who.Side != model.SideUnclear || !strings.Contains(g.Who.Reason, "can have filled the disk") {
		t.Errorf("%+v %+v", g, g.Who)
	}

	// Others on that node join the same group, and the numbers say how sure it is.
	for i := 2; i < 5; i++ {
		n := fmt.Sprintf("bad-%d", i)
		objs = append(objs, pod(n, of(n), on("node-7"), crashing))
	}
	res = newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{})
	if got := groupsOf(res); got != "node/node-7 comparison 5/5 4/36 bad-0,bad-1,bad-2,bad-3,bad-4" || !strings.Contains(textOf(res), "the facts of 2 of these workloads say") {
		t.Errorf("groups %s\n%s", got, textOf(res))
	}

	// Two nodes with a full disk are two problems.
	by["bad-1"] = diskFull("node-3")
	objs = append(fleet(), pod("bad-0", of("bad-0"), on("node-7"), crashing), pod("bad-1", of("bad-1"), on("node-3"), crashing))
	if got := groupsOf(newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{})); got != "" {
		t.Errorf("groups %s", got)
	}
}

// A cause that goes with the pod to the next node does not belong to a group about
// the node. One that the node can be behind does.
func TestWhichCausesBelongToANode(t *testing.T) {
	for _, c := range []struct {
		category model.HypothesisCategory
		claim    string
		in       bool
	}{
		{model.CatStorage, "The volume of PersistentVolumeClaim %s (10Gi) is full", false},
		{model.CatStorage, "The storage behind PersistentVolumeClaim %s is full", false},
		{model.CatStorage, "The emptyDir volume %s in memory is full. Its sizeLimit is 64Mi", false},
		{model.CatStorage, "The shared memory of the container (/dev/shm) is full", false},
		{model.CatStorage, "Storage limit exceeded: the pod used more ephemeral storage than its limit and was evicted", false},
		{model.CatStorage, "The disk of node node-7 is full. The application writes to the emptyDir volume %s, which is on that disk", true},
		{model.CatStorage, "The disk of the node behind the hostPath volume %s is full", true},
		{model.CatStorage, "The node gives the program no more file watches (inotify). No disk is full, although the error says so", true},
		{model.CatVolumeAttach, "Volume pvc-%s is still attached to another node", false},
		{model.CatVolumeAttach, "The node cannot mount a volume of the pod", true},
		{model.CatFailedUpdate, "The update of %s failed", false},
		{model.CatUpdateWaiting, "The update of %s waits", false},
		{model.CatDNS, "The cluster DNS has no ready pods", false},
		{model.CatCrashLoop, "The container %s exits", true},
		{model.CatNetwork, "The network plugin fails", true},
		{model.CatGPU, "The GPU driver is missing", true},
	} {
		objs, by := fleet(), map[string]*api.InvestigationResult{}
		for i := range 4 {
			n := fmt.Sprintf("bad-%d", i)
			claim := c.claim
			if strings.Contains(claim, "%s") {
				claim = fmt.Sprintf(claim, n)
			}
			objs, by[n] = append(objs, pod(n, of(n), on("node-7"), crashing)), verdict(model.SevHigh, 0.9, c.category, claim)
		}
		if got := groupsOf(newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{})); strings.Contains(got, "node/node-7") != c.in {
			t.Errorf("%s: in a group of the node: %v, want %v (%s)", c.claim, !c.in, c.in, got)
		}
	}
}

package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
)

// losesOn is loses, with the failed pods on one node and the pod that runs on another.
func losesOn(node string, pods ...lost) []runtime.Object {
	objs := loses(1, pods...)
	for i, o := range objs {
		if p, ok := o.(*corev1.Pod); ok {
			if p.Spec.NodeName = node; i == 2 {
				p.Spec.NodeName = "node-b"
			}
		}
	}
	return objs
}

// A workload that ends its own pods is broken, and the node that they were on has nothing
// to do with it, also when that node has a problem of its own.
func TestPodsThatFailAgainOnABadNode(t *testing.T) {
	pressed := func() ([]runtime.Object, []workload) {
		objs, ws := downNode()
		objs[0] = goodNode("node-a", func(n *corev1.Node) {
			n.Status.Conditions[1].Status, n.Status.Conditions[1].LastTransitionTime = corev1.ConditionTrue, ago(12*time.Minute)
		})
		return objs, ws
	}
	for name, node := range map[string]func() ([]runtime.Object, []workload){"it is down": downNode, "its disk is full": pressed} {
		t.Run(name, func(t *testing.T) {
			objs, ws := node()
			k := cluster(append(objs, losesOn("node-a", evictedAt(ownLimit, every(time.Minute, time.Minute, 3)...)...)...), ws...)
			res := diagnose(t, k, "deployment", "own")
			wantTop(t, res, model.CatStorage, "3 pods of deployment/prod/own failed like this")
			if len(res.Hypotheses) != 1 || strings.Contains(res.Incident.Note, "node-a") {
				t.Errorf("%d causes, note %q", len(res.Hypotheses), res.Incident.Note)
			}
			r, text := scanOf(t, k, nil)
			if len(r.Items) != 3 || len(r.Groups) != 1 || slices.Contains(r.Groups[0].Workloads, "deployment/prod/own") || strings.Contains(text, "ended there") {
				t.Errorf("%s", text)
			}
			g, answer := alertsAbout(t, k, "api", "web", "own")
			if len(g.Causes) != 1 || len(g.Causes[0].Explains) != 2 || len(g.NotExplained) != 1 {
				t.Errorf("%s", answer)
			}
		})
	}
}

// Pods of two workloads fail only on node-a. That is about the node, unless one of them
// ends its pods by itself wherever they run.
func TestNodeReportAndPodsThatFailAgain(t *testing.T) {
	for name, c := range map[string]struct {
		lost []lost
		node bool
	}{
		"it loses one pod after the other": {evictedAt(ownLimit, every(time.Minute, time.Minute, 3)...), false},
		"it lost one":                      {evictedAt(ownLimit, time.Minute), true},
	} {
		t.Run(name, func(t *testing.T) {
			objs := append(losesOn("node-b", c.lost...), goodNode("node-b", nil), copyOn("node-b", healthy("api")))
			bad := objs[2].(*corev1.Pod).DeepCopy()
			bad.Name, bad.Spec.NodeName, bad.Status = "own-abc12-bad", "node-a", crashing("own").status
			k := nodeCluster(append(objs, bad, goodNode("node-a", nil)), crashing("api"))
			top := topHypothesis(diagnoseNodeOn(t, "node-a", k))
			if (top != nil && strings.Contains(top.Claim, "fail only on node node-a")) != c.node {
				t.Errorf("top = %+v", top)
			}
		})
	}
}

// Only some are read in full, and all of them count.
func TestAllFailuresCount(t *testing.T) {
	for _, n := range []int{5, 84} {
		objs := loses(1, evictedAt(ownLimit, every(20*time.Second, 30*time.Second, n)...)...)
		want := fmt.Sprintf("%d pods of deployment/prod/own failed like this in the last 30 minutes, the last one less than a minute ago", n)
		res := investigateTarget(t, answerLogs(fake.NewSimpleClientset(objs...)), model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "own"})
		wantTop(t, res, model.CatStorage, want)
		if gaps := fmt.Sprint(res.EvidenceGaps); !strings.Contains(gaps, fmt.Sprintf("only the newest 3 and the oldest of %d failed pods are read in full", n)) {
			t.Errorf("gaps = %s", gaps)
		}
		if _, text := scanText(t, objs); !strings.Contains(text, want) {
			t.Errorf("%s", text)
		}
	}
}

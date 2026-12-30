package scan

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/pkg/api"
)

func crashedOnce(p *corev1.Pod) {
	p.Status = corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true, RestartCount: 1, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Time{Time: now.Add(-10 * time.Minute)}}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1, FinishedAt: metav1.Time{Time: now.Add(-11 * time.Minute)}}}}}}
}

// A pod that restarted once is no broken member of a group and no healthy pod in
// its numbers. Several of them on one node are still a reason to look at the node.
func TestRestartedPodsAndGroups(t *testing.T) {
	const note = "look at the node"
	for name, c := range map[string]struct {
		broken, once []string // the nodes of the pods
		groups, fact string
		notes        int
	}{
		"broken and restarted":      {[]string{"node-7", "node-7", "node-7", "node-7"}, []string{"node-7", "node-7", "node-7", "node-7"}, "node/node-7 comparison 4/4 4/36 bad-0,bad-1,bad-2,bad-3", "4 more workload(s) there restarted and are ready again", 0},
		"too few broken ones":       {[]string{"node-7"}, []string{"node-7", "node-7", "node-3"}, "", "", 0},
		"restarted only":            {nil, []string{"node-7", "node-7", "node-7", "node-7"}, "", "", 1},
		"three can be chance":       {nil, []string{"node-7", "node-7", "node-7"}, "", "", 0},
		"restarted all over":        {nil, []string{"node-1", "node-4", "node-7"}, "", "", 0},
		"one restarted per node, 4": {nil, []string{"node-1", "node-2", "node-7", "node-7"}, "", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			objs, by := fleet(), map[string]*api.InvestigationResult{}
			for i, at := range c.broken {
				n := fmt.Sprintf("bad-%d", i)
				objs, by[n] = append(objs, pod(n, of(n), on(at), crashing)), probeFails(n, at)
			}
			for i, at := range c.once {
				n := fmt.Sprintf("once-%d", i)
				objs = append(objs, pod(n, of(n), on(at), crashedOnce))
			}
			res := newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{Max: 50})
			if len(res.Restarted) != len(c.once) || len(res.Items) != len(c.broken) {
				t.Fatalf("%d restarted, %d items", len(res.Restarted), len(res.Items))
			}
			if got := groupsOf(res); got != c.groups {
				t.Errorf("groups %q", got)
			}
			if text := textOf(res); c.fact != "" && !strings.Contains(text, c.fact) {
				t.Errorf("no %q in\n%s", c.fact, text)
			}
			notes := strings.Join(res.Notes, "\n")
			if strings.Count(notes, note) != c.notes || c.notes > 0 && !strings.Contains(notes, "4 of the 4 workloads that restarted and are ready again run on node node-7, and 4 of the 36 others") {
				t.Errorf("notes %q", res.Notes)
			}
		})
	}
}

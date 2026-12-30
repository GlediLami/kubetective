package cli

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/model"
)

// deployment/dead/oldcrash of the live run: the node died between a crash and the next
// wait, so the state is terminated and not CrashLoopBackOff.
func TestACrashLoopWhoseNodeDiedAtTheCrash(t *testing.T) {
	for name, c := range map[string]struct {
		restarts int32
		exit     corev1.ContainerStateTerminated
		own      bool
	}{
		"7 restarts":           {7, corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}, true},
		"the first crash":      {0, corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}, false},
		"stopped from outside": {7, corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}, false},
		"nobody saw the end":   {7, corev1.ContainerStateTerminated{ExitCode: 137, Reason: "ContainerStatusUnknown"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			objs, ws := downNode()
			w := crashing("own")
			w.age, w.spec.NodeName = 24*time.Minute, "node-a"
			at := ago(13 * time.Minute)
			if c.restarts == 0 {
				at = ago(18 * time.Minute) // long before the node, so only their number says that it is no loop
			}
			c.exit.FinishedAt = at
			w.status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: at}}
			w.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", RestartCount: c.restarts, State: corev1.ContainerState{Terminated: &c.exit}}
			k := cluster(objs, append(ws, w)...)
			r, text := scanOf(t, k, nil)
			if len(r.Groups) != 1 || (len(r.Groups[0].Workloads) == 2) != c.own {
				t.Errorf("%s", text)
			}
			top := topHypothesis(investigateTarget(t, k, model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "own"}))
			if c.exit.ExitCode == 1 && (top == nil || (top.Category != model.CatNodeDown) != c.own) {
				t.Errorf("top %+v", top)
			}
		})
	}
}

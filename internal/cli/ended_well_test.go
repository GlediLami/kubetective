package cli

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

// endedWell is deployment/dead/ea of the live run: its program ended with 0 when the node
// evicted the pod. The phase is Succeeded, and only the event knows of an eviction.
func endedWell(ready int32, message string) []runtime.Object {
	objs := healthy("own").objects()
	objs[0].(*appsv1.Deployment).Status = appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: ready, UpdatedReplicas: 1}
	old := objs[2].(*corev1.Pod).DeepCopy()
	old.Name, old.Spec.NodeName, old.CreationTimestamp = "own-abc12-old", "node-a", ago(20*time.Minute)
	old.Status = corev1.PodStatus{Phase: corev1.PodSucceeded, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: ago(3 * time.Minute)}},
		ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Completed", FinishedAt: ago(3 * time.Minute)}}}}}
	objs[2].(*corev1.Pod).Spec.NodeName = "node-b"
	if ready == 0 {
		objs[2].(*corev1.Pod).Spec.NodeName = ""
		objs[2].(*corev1.Pod).Status = corev1.PodStatus{Phase: corev1.PodPending}
	}
	objs = append(objs, old, goodNode("node-b", nil))
	if message != "" {
		objs = append(objs, &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e", Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: old.Name}, Reason: "Evicted", Message: message, Type: "Warning", Count: 1, FirstTimestamp: ago(3 * time.Minute), LastTimestamp: ago(3 * time.Minute)})
	}
	return objs
}

func TestAnEvictedPodThatEndedWell(t *testing.T) {
	const condition, line = "The node had condition: [MemoryPressure]. ", "Pod own-abc12-old ended on node node-a, which reports MemoryPressure now"
	for name, c := range map[string]struct {
		ready    int32
		message  string
		pressure bool
		healthy  bool
		node     bool // the note names it
	}{
		"the node still has it":  {1, condition, true, true, true},
		"the node is well again": {1, condition, false, true, false},
		"it was its own limit":   {1, ownLimit, true, true, false},
		"nobody evicted it":      {1, "", true, true, false},
		"nothing took its place": {0, condition, true, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			n := goodNode("node-a", nil)
			if c.pressure {
				n = goodNode("node-a", underPressure)
			}
			res := investigateTarget(t, cluster(append(endedWell(c.ready, c.message), n)), model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "own"})
			top, inc := topHypothesis(res), res.Incident
			if (top == nil && inc.Severity == model.SevInfo) != c.healthy {
				t.Fatalf("%s %s, top %+v", inc.Status, inc.Severity, top)
			}
			if c.healthy && (strings.Contains(inc.Note, line) != c.node || !strings.Contains(inc.Note, "1 pod(s) ended")) {
				t.Errorf("note %q", inc.Note)
			}
		})
	}
}

// For a Job, a pod that ended with 0 is the work done and no leftover.
func TestAJobPodThatSucceededIsNoLeftover(t *testing.T) {
	objs := finishedJob()
	done := objs[1].(*corev1.Pod).DeepCopy()
	done.Name, done.Status = "reindex-ok", corev1.PodStatus{Phase: corev1.PodSucceeded}
	res := investigateTarget(t, cluster([]runtime.Object{objs[0], done}), model.ResourceRef{Kind: "job", Namespace: "prod", Name: "reindex"})
	if strings.Contains(res.Incident.Note, "ended") {
		t.Errorf("note %q", res.Incident.Note)
	}
}

package cli

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

// failsSince is a pod on the node with a fault of its own.
func failsSince(w workload, node string, d time.Duration) workload {
	w.age, w.spec.NodeName = max(w.age, d+time.Minute), node
	w.status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: ago(d)}}
	return w
}

// loops crashed so often, and the last time d ago.
func loops(name string, restarts int32, d time.Duration) workload {
	w := crashing(name)
	w.age = d + time.Hour
	s := &w.status.ContainerStatuses[0]
	s.RestartCount, s.LastTerminationState.Terminated.FinishedAt = restarts, ago(d)
	return w
}

// startsAgain is the same pod while its container runs, since d.
func startsAgain(w workload, d time.Duration) workload {
	w.status.ContainerStatuses[0].State = corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: ago(d)}}
	return w
}

func waits(w workload, d string) workload {
	w.status.ContainerStatuses[0].State.Waiting.Message = "back-off " + d + " restarting failed container=app pod=own_prod(1)"
	return w
}

func withoutConfigMap(name string) workload {
	w := healthy(name)
	w.spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "nowhere"}}}}
	w.status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting("CreateContainerConfigError", `configmap "nowhere" not found`)}}}
	return w
}

// What failed before the node did keeps its own cause, in the group, in the alert and alone.
func TestOwnFaultOnANodeThatIsDown(t *testing.T) {
	for name, c := range map[string]struct {
		w       workload
		cause   model.HypothesisCategory
		ofGroup bool
	}{
		"a missing ConfigMap":                     {failsSince(withoutConfigMap("own"), "node-a", time.Hour), model.CatMissingConfig, false},
		"it is missing for 13 minutes":            {failsSince(withoutConfigMap("own"), "node-a", 13*time.Minute), model.CatMissingConfig, false},
		"a crash loop":                            {failsSince(crashing("own"), "node-a", time.Hour), model.CatCrashLoop, false},
		"a crash loop, ready for a moment since":  {failsSince(loops("own", 8, 13*time.Minute), "node-a", 13*time.Minute), model.CatCrashLoop, false},
		"the kubelet waits for 5 minutes already": {failsSince(waits(loops("own", 8, 13*time.Minute), "5m0s"), "node-a", 13*time.Minute), model.CatCrashLoop, false},
		"the other restarts are of another time":  {failsSince(waits(loops("own", 8, 13*time.Minute), "20s"), "node-a", 13*time.Minute), model.CatNodeDown, true},
		"it had just started again":               {failsSince(startsAgain(loops("own", 8, 13*time.Minute), 12*time.Minute+20*time.Second), "node-a", 12*time.Minute), model.CatCrashLoop, false},
		"it crashes since a moment before":        {failsSince(loops("own", 2, 13*time.Minute), "node-a", 13*time.Minute), model.CatNodeDown, true},
		"it crashes since the node has a problem": {failsSince(loops("own", 4, 9*time.Minute), "node-a", 11*time.Minute), model.CatNodeDown, true},
		"it crashed often, and long ago":          {failsSince(startsAgain(loops("own", 8, 25*time.Hour), 25*time.Hour), "node-a", 12*time.Minute), model.CatNodeDown, true},
		"not ready since the node went":           {failsSince(notReady("own", nil), "node-a", 12*time.Minute), model.CatNodeDown, true},
		"a minute before the node said":           {failsSince(notReady("own", nil), "node-a", 13*time.Minute), model.CatNodeDown, true},
	} {
		t.Run(name, func(t *testing.T) {
			objs, ws := downNode()
			k := cluster(objs, append(ws, c.w)...)
			res := diagnose(t, k, "deployment", "own")
			if top := topHypothesis(res); top == nil || top.Category != c.cause {
				t.Fatalf("top = %+v", top)
			}
			if c.ofGroup != (res.Incident.Status == "NODENOTREADY") {
				t.Errorf("status %s", res.Incident.Status)
			}
			r, text := scanOf(t, k, nil)
			if len(r.Groups) != 1 || strings.Contains(strings.Join(r.Groups[0].Workloads, " "), "/own") != c.ofGroup {
				t.Errorf("%s", text)
			}
			g, answer := alertsAbout(t, k, "api", "web", "own")
			if len(g.Causes) != 1 || (len(g.Causes[0].Explains) == 3) != c.ofGroup || (len(g.NotExplained) == 1) == c.ofGroup {
				t.Errorf("%s", answer)
			}
		})
	}
}

// A container that never started called nobody.
func TestOwnFaultAndAServiceThatIsDown(t *testing.T) {
	var objs []runtime.Object
	db := brokenImage("db")
	calls := func(w workload) workload {
		w.spec.Containers[0].Env = []corev1.EnvVar{{Name: "DB", Value: "http://db:80"}}
		return w
	}
	k := cluster(objs, db, calls(failsSince(withoutConfigMap("own"), "node-a", time.Hour)), calls(crashing("a")), calls(crashing("b")))
	if top := topHypothesis(diagnose(t, k, "deployment", "own")); top == nil || top.Category != model.CatMissingConfig {
		t.Errorf("top = %+v", top)
	}
	r, text := scanOf(t, k, nil)
	if len(r.Groups) != 1 || len(r.Groups[0].Workloads) != 2 || strings.Contains(strings.Join(r.Groups[0].Workloads, " "), "/own") {
		t.Errorf("%s", text)
	}
}

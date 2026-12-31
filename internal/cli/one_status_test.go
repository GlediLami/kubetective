package cli

import (
	"fmt"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/model"
)

// Between two evictions no pod is up. The pressure of the node ranks higher as a status,
// but the cause is the limit.
func TestStatusAndCauseAreOneStory(t *testing.T) {
	for name, c := range map[string]struct {
		message, status string
		cat             model.HypothesisCategory
	}{
		"its own limit":       {ownLimit, "EVICTED", model.CatStorage},
		"evicted by the node": {fmt.Sprintf(memoryLow, "20Mi", "0"), "NODEPRESSURE", model.CatNode},
	} {
		objs := losesOn("node-a", evictedAt(c.message, every(time.Minute, time.Minute, 4)...)...)
		objs[0].(*appsv1.Deployment).Status.ReadyReplicas = 0
		next := objs[2].(*corev1.Pod)
		next.Spec.NodeName, next.CreationTimestamp = "node-a", ago(5*time.Second)
		next.Status = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting("ContainerCreating", "")}}}
		res := diagnoseMany(t, append(objs, goodNode("node-a", underPressure)), "deployment")
		if top := topHypothesis(res); top == nil || top.Category != c.cat || res.Incident.Status != c.status || res.Incident.Severity != model.SevHigh {
			t.Errorf("%s: %s %s, %+v", name, res.Incident.Status, res.Incident.Severity, top)
		}
	}
}

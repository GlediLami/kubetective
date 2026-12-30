package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/model"
)

// The only live pod is on a dead node, so the node comes first. The loop goes on when the
// node is back, and must not be forgotten.
func TestADeadNodeDoesNotHideALoop(t *testing.T) {
	const also = "deployment/prod/own also keeps failing by its own limit"
	for name, c := range map[string]struct {
		pods []lost
		want bool
	}{
		"a loop until the node died": {evictedAt(ownLimit, every(time.Minute, 13*time.Minute, 5)...), true},
		"one eviction":               {evictedAt(ownLimit, 13*time.Minute), false},
		"evicted by the node":        {evictedAt(fmt.Sprintf(memoryLow, "20Mi", "0"), every(time.Minute, 13*time.Minute, 5)...), false},
	} {
		t.Run(name, func(t *testing.T) {
			objs, _ := downNode()
			own := losesOn("node-a", c.pods...)
			own[0].(*appsv1.Deployment).Status.ReadyReplicas = 0
			live := notReady("own", nil).objects()[2].(*corev1.Pod)
			live.Spec.NodeName, live.CreationTimestamp = "node-a", ago(13*time.Minute)
			live.Status.Conditions[0].LastTransitionTime = ago(11 * time.Minute)
			own[2] = live
			res := diagnoseMany(t, append(objs, own...), "deployment")
			top := topHypothesis(res)
			if top == nil || top.Category != model.CatNodeDown || res.Incident.Status != "NODENOTREADY" {
				t.Fatalf("%s, top %+v", res.Incident.Status, top)
			}
			if strings.Contains(res.Incident.Note, also) != c.want || c.want && !strings.Contains(res.Incident.Note, "5 of its pods") {
				t.Errorf("note %q", res.Incident.Note)
			}
			r, text := scanOf(t, cluster(append(objs, own...)), nil)
			if len(r.Items) != 1 || r.Items[0].Category != model.CatNodeDown || strings.Count(text, also) != map[bool]int{true: 1}[c.want] {
				t.Errorf("%s", text)
			}
			var b strings.Builder
			if err := writeShort(&b, res, nil); err != nil || strings.Contains(b.String(), "NOTE: "+also) != c.want {
				t.Errorf("%v\n%s", err, b.String())
			}
		})
	}
}

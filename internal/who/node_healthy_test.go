package who

import (
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The nodes of pods that were read in short are not read. A good node of another pod says
// nothing about them.
func TestTheNodeOfThePodLooksHealthy(t *testing.T) {
	at := model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "own"}
	cond := func(node, typ, status string) model.Observation {
		return model.Observation{Kind: "node.condition", Resource: model.ResourceRef{Kind: "node", Name: node}, Payload: map[string]any{"type": typ, "status": status}}
	}
	for name, c := range map[string]struct {
		conditions []model.Observation
		want       bool
	}{
		"its node is fine":       {[]model.Observation{cond("a", "Ready", "True")}, true},
		"only another one read":  {[]model.Observation{cond("b", "Ready", "True")}, false},
		"its node has a problem": {[]model.Observation{cond("a", "Ready", "True"), cond("a", "DiskPressure", "True")}, false},
		"no node was read":       {nil, false},
	} {
		pod := model.Observation{Kind: "pod.state", Resource: at, Payload: map[string]any{"node": "a"}}
		v := &view{res: &api.InvestigationResult{Observations: append(c.conditions, pod)}, at: at}
		if got := nodeHealthy(v); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

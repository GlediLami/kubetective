package redact

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

func TestRedactNodeFacts(t *testing.T) {
	node := model.ResourceRef{Kind: "node", Name: "acme-gpu-pool-7"}
	inc := &model.Incident{ID: "i", Meta: model.IncidentMeta{Target: "node/acme-gpu-pool-7"}, Observations: []model.Observation{
		{ID: "1", Kind: "node.state", Resource: node, Payload: map[string]any{"taints": []any{
			map[string]any{"taint_key": "acme.example/team", "node_taint": "acme.example/team=billing:NoSchedule", "effect": "NoSchedule"},
			map[string]any{"taint_key": "node.kubernetes.io/unschedulable", "node_taint": "node.kubernetes.io/unschedulable:NoSchedule", "effect": "NoSchedule"}}}},
		{ID: "2", Kind: "volume.attachment", Resource: node, Payload: map[string]any{"volume_name": "pvc-acme-ledger", "driver": "ebs.csi.aws.com", "problem": "attach",
			"message": "cannot attach pvc-acme-ledger to acme-gpu-pool-7"}},
		{ID: "3", Kind: "node.pods", Resource: node, Payload: map[string]any{"failing": []any{
			map[string]any{"pod": "ledger-abc12-x1", "in_namespace": "acme-billing", "kind": "deployment", "workload": "ledger", "reason": "CrashLoopBackOff"}}}},
	}}
	out, _ := New(Options{}).Incident(inc)
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"acme", "billing", "ledger"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("%q is left in %s", secret, b)
		}
	}
	for _, keep := range []string{"node.kubernetes.io/unschedulable:NoSchedule", "CrashLoopBackOff", "ebs.csi.aws.com", `"kind":"deployment"`} {
		if !strings.Contains(string(b), keep) {
			t.Errorf("%q is gone from %s", keep, b)
		}
	}
}

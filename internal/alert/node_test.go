package alert

import (
	"encoding/json"
	"testing"
)

// Alerts about a node carry the labels of the exporter that reported them, and
// alerts about a pod often carry its node.
func TestTargetOfANodeAlert(t *testing.T) {
	const ksm = `"job":"kube-state-metrics","namespace":"monitoring","pod":"kube-state-metrics-7d9f-x2x","container":"kube-state-metrics"`
	for name, c := range map[string]struct{ labels, want string }{
		"not ready":               {`"alertname":"KubeNodeNotReady","node":"worker-1","condition":"Ready","status":"true",` + ksm, "node/worker-1"},
		"unreachable":             {`"alertname":"KubeNodeUnreachable","node":"ip-10-0-1-2.eu-west-1.compute.internal","effect":"NoSchedule",` + ksm, "node/ip-10-0-1-2.eu-west-1.compute.internal"},
		"kubelet":                 {`"alertname":"KubeletTooManyPods","node":"worker-1","namespace":"kube-system"`, "node/worker-1"},
		"own rule on a condition": {`"alertname":"OurNodeRule","node":"worker-1","condition":"MemoryPressure",` + ksm, "node/worker-1"},
		"only the node":           {`"alertname":"OurNodeRule","node":"worker-1"`, "node/worker-1"},
		"renamed":                 {`"alertname":"KubeNodeNotReady","exported_node":"worker-1","node":"worker-9",` + ksm, "node/worker-1"},
		// The node is only where the workload, or the exporter, runs.
		"pod on a node":           {`"alertname":"KubePodNotReady","namespace":"prod","pod":"api-1","node":"worker-1"`, "pod/prod/api-1"},
		"deployment, and a node":  {`"alertname":"KubeDeploymentReplicasMismatch","deployment":"api","node":"worker-1",` + ksm, "deployment/monitoring/api"},
		"exporter with a node":    {`"alertname":"KubePodNotReady","exported_namespace":"prod","exported_pod":"api-1","node":"worker-1","condition":"true",` + ksm, "pod/prod/api-1"},
		"namespace, and a node":   {`"alertname":"OurRule","namespace":"prod","node":"worker-1"`, "namespace/prod"},
		"a node alert without it": {`"alertname":"KubeNodeNotReady","namespace":"monitoring"`, "namespace/monitoring"},
		"a node with a bad name":  {`"alertname":"KubeNodeNotReady","node":"a b; rm","namespace":"monitoring"`, "namespace/monitoring"},
	} {
		var labels map[string]any
		if err := json.Unmarshal([]byte("{"+c.labels+"}"), &labels); err != nil {
			t.Fatal(err)
		}
		if ref, _ := targetFromLabels(labels); ref.String() != c.want {
			t.Errorf("%s: %s, want %s", name, ref, c.want)
		}
	}
	for text, want := range map[string]string{
		"node/worker-1":                     "node/worker-1",
		"Node worker-1 is not ready":        "node/worker-1",
		"node/worker-1 -n prod":             "node/worker-1",
		"node exporter down on api-7f":      "",
		"pod/api-1 on node worker-1 failed": "pod/api-1",
	} {
		if ref, ok := targetFromText(text); ok != (want != "") && want != "" || want != "" && ref.String() != want || want == "" && ref.Kind == "node" {
			t.Errorf("%q: %s, want %s", text, ref, want)
		}
	}
}

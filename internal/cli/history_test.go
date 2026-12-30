package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

var historyPod = model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "orders-0"}

func factAt(kind string, ago time.Duration, payload map[string]any) model.Observation {
	return model.Observation{ID: kind + ago.String() + payloadID(payload), Kind: kind, Resource: historyPod, Timestamp: testNow.Add(-ago), Payload: payload}
}

func payloadID(p map[string]any) string { s, _ := p["reason"].(string); return s }

func judge(t *testing.T, obs ...model.Observation) *api.InvestigationResult {
	t.Helper()
	res, err := newEngine(fixedC{obs}).Investigate(context.Background(), &api.InvestigationRequest{Target: historyPod, Window: api.Since(3 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// upSince is a pod that started then and is ready.
func upSince(d time.Duration, restarts int) []model.Observation {
	return []model.Observation{
		factAt("pod.state", d, map[string]any{"phase": "Running", "node": "node-1", "age_seconds": int(d.Seconds()) + 60}),
		factAt("container.spec", d, map[string]any{"container": "app", "image": "orders:1", "limits": map[string]any{"cpu": "20m"}, "probes": []map[string]any{{"type": "liveness", "budget_seconds": 30}}}),
		factAt("container.running", d, map[string]any{"container": "app", "ready": true, "restarts": restarts, "running_seconds": int(d.Seconds())}),
		factAt("log.snippet", d, map[string]any{"container": "app", "lines": []string{"starting"}}),
	}
}

// oldEvents holds one event for every analyzer that reads events of a pod.
var oldEvents = map[string]map[string]any{
	"scheduling":        {"reason": "FailedScheduling", "message": "0/1 nodes are available: 1 node(s) had untolerated taint(s)."},
	"volumeattach":      {"reason": "FailedAttachVolume", "message": `Multi-Attach error for volume "pvc-1" Volume is already used by pod(s) orders-old`},
	"volume mount":      {"reason": "FailedMount", "message": `MountVolume.SetUp failed for volume "data" : rpc error: code = Internal desc = no such device`},
	"missingref mount":  {"reason": "FailedMount", "message": `MountVolume.SetUp failed for volume "tls" : secret "orders-tls" not found`},
	"missingref env":    {"reason": "Failed", "message": `Error: secret "orders" not found`},
	"imagepull":         {"reason": "Failed", "message": `Failed to pull image "orders:1": not found`},
	"imagepull backoff": {"reason": "BackOff", "message": `Back-off pulling image "orders:1"`},
	"sandbox":           {"reason": "FailedCreatePodSandBox", "message": `failed to setup network for sandbox: plugin type="calico" failed`},
	"network":           {"reason": "NetworkNotReady", "message": "network is not ready: cni plugin not initialized"},
	"probe readiness":   {"reason": "Unhealthy", "message": `Readiness probe failed: Get "http://10.0.0.4:8181/ready": dial tcp 10.0.0.4:8181: connect: connection refused`},
	"probe liveness":    {"reason": "Unhealthy", "message": "Liveness probe failed: HTTP probe failed with statuscode: 503"},
	"probe error":       {"reason": "ProbeError", "message": "Startup probe error: connection reset"},
	"probe kill":        {"reason": "Killing", "message": "Container app failed liveness probe, will be restarted", "type": "Normal"},
	"probe address":     {"reason": "Unhealthy", "message": `Readiness probe failed: command timed out: "curl http://db:5432/" timed out after 1s`},
	"cputhrottle":       {"reason": "Unhealthy", "message": "Liveness probe failed: context deadline exceeded (Client.Timeout exceeded while awaiting headers)"},
	"crashloop":         {"reason": "BackOff", "message": "Back-off restarting failed container app in pod orders-0"},
	"oom":               {"reason": "OOMKilling", "message": "Memory cgroup out of memory"},
	"eviction":          {"reason": "Evicted", "message": "The node was low on resource: memory."},
	"dns":               {"reason": "Failed", "message": "dial tcp: lookup db on 10.96.0.10:53: no such host"},
}

func TestAnOldEventOfAHealthyPodIsNoFault(t *testing.T) {
	for name, p := range oldEvents {
		for _, restarts := range []int{0, 1} {
			ev := map[string]any{"type": "Warning", "count": 3}
			for k, v := range p {
				ev[k] = v
			}
			res := judge(t, append(upSince(20*time.Minute, restarts), factAt("event.recorded", 21*time.Minute, ev))...)
			if len(res.Hypotheses) > 0 || len(res.Findings) > 0 || len(res.Incident.Unexplained) > 0 || len(res.Recommendations) > 0 {
				t.Errorf("%s: a healthy pod is reported as %s (%v)", name, res.Incident.Status, res.Hypotheses)
			}
		}
	}
}

// A record of events alone has no state that could disprove them.
func TestAnEventWithoutAStateStillCounts(t *testing.T) {
	for _, name := range []string{"scheduling", "missingref mount", "missingref env", "probe readiness", "probe liveness", "oom", "eviction", "dns"} {
		res := judge(t, factAt("event.recorded", 5*time.Minute, oldEvents[name]))
		if len(res.Hypotheses) == 0 {
			t.Errorf("%s: nothing found", name)
			continue
		}
		if strings.HasSuffix(res.Findings[0].ID, ".") {
			t.Errorf("%s: finding without a resource", name)
		}
	}
}

// The other side: the state still shows the problem.
func TestAnEventCountsWhileTheProblemLasts(t *testing.T) {
	event := func(name string, ago time.Duration) model.Observation {
		return factAt("event.recorded", ago, oldEvents[name])
	}
	pending := func(node string) model.Observation {
		return factAt("pod.state", 10*time.Minute, map[string]any{"phase": "Pending", "node": node, "age_seconds": 600})
	}
	creating := factAt("container.waiting", 10*time.Minute, map[string]any{"container": "app", "reason": "ContainerCreating"})
	notReady := upSince(5*time.Minute, 0)
	notReady[2].Payload["ready"] = false
	for _, c := range []struct {
		name string
		obs  []model.Observation
		want model.HypothesisCategory
	}{
		{"no node yet", []model.Observation{pending(""), event("scheduling", time.Minute)}, model.CatScheduling},
		{"volume in use", []model.Observation{pending("node-1"), creating, event("volumeattach", time.Minute)}, model.CatVolumeAttach},
		{"no sandbox", []model.Observation{pending("node-1"), creating, event("sandbox", time.Minute)}, model.CatNetwork},
		{"secret missing", []model.Observation{pending("node-1"), creating, event("missingref mount", time.Minute)}, model.CatMissingSecret},
		{"not ready", append(notReady, event("probe readiness", time.Minute)), model.CatProbe},
		{"restarted by the probe a minute ago", append(upSince(time.Minute, 4), event("probe liveness", 65*time.Second), event("probe kill", 65*time.Second)), model.CatProbe},
		{"liveness fails now", append(upSince(20*time.Minute, 0), event("probe liveness", 5*time.Second)), model.CatProbe},
	} {
		res := judge(t, c.obs...)
		if len(res.Hypotheses) == 0 || res.Hypotheses[0].Category != c.want {
			t.Errorf("%s: %s %v", c.name, res.Incident.Status, res.Hypotheses)
		}
	}
}

// A StatefulSet gives the new pod the name of the old one.
func TestEventsOfAnEarlierPodWithTheSameName(t *testing.T) {
	fresh := []model.Observation{
		factAt("resource.owner", 5*time.Minute, map[string]any{"owner_kind": "StatefulSet", "owner_name": "orders"}),
		factAt("pod.state", 5*time.Minute, map[string]any{"phase": "Pending", "node": "node-1", "age_seconds": 300}),
		factAt("container.waiting", 5*time.Minute, map[string]any{"container": "app", "reason": "ContainerCreating"}),
	}
	res := judge(t, append(fresh, factAt("event.recorded", 15*time.Minute, oldEvents["missingref mount"]))...)
	if len(res.Hypotheses) > 0 {
		t.Errorf("the old pod's event explains the new one: %v", res.Hypotheses)
	}
	if res = judge(t, append(fresh, factAt("event.recorded", time.Minute, oldEvents["missingref mount"]))...); len(res.Hypotheses) == 0 {
		t.Error("its own event is lost")
	}
}

func TestCoreDNSThatStartsIsNoDNSFailure(t *testing.T) {
	ev := factAt("event.recorded", 20*time.Minute, map[string]any{"type": "Normal", "reason": "Pulled", "message": `Container image "registry.k8s.io/coredns/coredns:v1.14.2" already present on machine`})
	quiet(t, judge(t, append(upSince(20*time.Minute, 0), ev)...))
	if res := judge(t, factAt("event.recorded", time.Minute, map[string]any{"type": "Warning", "reason": "Failed", "message": "lookup db on kube-dns: no such host"})); len(res.Hypotheses) == 0 {
		t.Error("a real lookup failure is lost")
	}
}

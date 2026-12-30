package kubernetes

import (
	"context"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// dnsPlaces are where a cluster runs its DNS. Nearly every distribution keeps the label
// k8s-app=kube-dns, whatever the Deployment is called. OpenShift has its own.
var dnsPlaces = []struct{ namespace, label, value, service string }{
	{"kube-system", "k8s-app", "kube-dns", "kube-dns"},
	{"openshift-dns", "dns.operator.openshift.io/daemonset-dns", "default", "dns-default"},
}

// clusterDNS looks at the pods that answer name lookups. It is only asked when a log
// names a lookup that failed.
func (c *run) clusterDNS(ctx context.Context, obs []model.Observation, logs bool) []model.Observation {
	if !slices.ContainsFunc(obs, lookupFailed) {
		return nil
	}
	for _, at := range dnsPlaces {
		pods, err := c.listPods(ctx, at.namespace)
		if err != nil {
			c.unreadFor(err, "pods", at.namespace, "whether the cluster DNS runs", needDNS)
			return nil
		}
		var found []*corev1.Pod
		for i := range pods {
			if pods[i].Labels[at.label] == at.value && pods[i].DeletionTimestamp == nil {
				found = append(found, &pods[i])
			}
		}
		if len(found) > 0 {
			return []model.Observation{c.dnsState(ctx, at.namespace, at.service, found, logs)}
		}
	}
	// Without a pod, only the Deployment can say that the DNS was scaled down. That one
	// is read anyway.
	return nil
}

func lookupFailed(o model.Observation) bool {
	return o.Kind == "log.snippet" && slices.ContainsFunc(analyze.PayloadStrings(o.Payload, "lines"), analyze.LookupFailed)
}

func (c *run) dnsState(ctx context.Context, ns, service string, pods []*corev1.Pod, logs bool) model.Observation {
	ready := 0
	var bad *corev1.Pod
	for _, p := range pods {
		if podReady(p) {
			ready++
		} else if bad == nil {
			bad = p
		}
	}
	payload := map[string]any{"ready": ready, "total": len(pods)}
	if len(pods[0].OwnerReferences) > 0 {
		kind := workloadKind(pods[0])
		if kind != "" {
			payload["workload_kind"], payload["workload"] = kind, WorkloadName(pods[0])
		}
	}
	if bad != nil && ready == 0 {
		payload["failing_pod"], payload["failing_reason"] = bad.Name, PodProblem(bad)
		if logs && len(bad.Spec.Containers) > 0 {
			if line := c.lastError(ctx, bad); line != "" {
				payload["failing_log"] = line
			}
		}
	}
	return collect.NewObservation("dns.state", model.SourceRef{System: "k8s", Query: "list the pods of the cluster DNS"}, time.Time{},
		model.ResourceRef{Kind: "service", Namespace: ns, Name: service}, payload, 1.0)
}

// lastError is the line of a pod outside of the target that says why it fails, without
// secrets and addresses.
func (c *run) lastError(ctx context.Context, pod *corev1.Pod) string {
	for _, previous := range []bool{true, false} {
		raw, err := c.readLog(ctx, pod, pod.Spec.Containers[0].Name, DefaultMaxLogLines, previous)
		if err != nil {
			continue // not started yet, or no log of an earlier run
		}
		o := model.Observation{Payload: map[string]any{"lines": strings.Split(strings.TrimSpace(string(raw)), "\n")}}
		if line, ok := analyze.ErrorLine(o); ok {
			return line
		}
	}
	return ""
}

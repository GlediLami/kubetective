package kubernetes

import (
	"context"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// maxSimilar bounds the names offered for a target that does not exist.
const maxSimilar = 3

// targetKinds are the resources behind the kinds that can be investigated.
var targetKinds = map[string]string{
	"pod": "pods", "deployment": "deployments", "statefulset": "statefulsets", "daemonset": "daemonsets", "service": "services",
	"job": "jobs", "cronjob": "cronjobs", "ingress": "ingresses", "httproute": "httproutes", "gateway": "gateways", "certificate": "certificates", "namespace": "namespaces", "node": "nodes",
	"hpa": "horizontalpodautoscalers",
}

// apiMissing reports a kind that the cluster does not have, which also is a 404.
func apiMissing(err error) bool {
	return strings.Contains(err.Error(), "could not find the requested resource")
}

// missingTarget says that the target does not exist, and which names are close.
func (c *run) missingTarget(ctx context.Context, t model.ResourceRef) model.Observation {
	p := map[string]any{}
	kind := model.CanonicalKind(t.Kind)
	if s := c.similar(ctx, kind, t); len(s) > 0 {
		p["similar"] = s
	} else if kind != "namespace" && t.Namespace != "" {
		_, err := c.client.CoreV1().Namespaces().Get(ctx, t.Namespace, metav1.GetOptions{})
		p["namespace_missing"] = apierrors.IsNotFound(err)
	}
	if l := c.scalersOf(ctx, kind, t); len(l) > 0 {
		p["scaled_by"] = l
	}
	return collect.NewObservation("target.missing", model.SourceRef{System: "k8s", Query: "read the target"}, time.Time{},
		model.ResourceRef{Kind: kind, Namespace: t.Namespace, Name: t.Name}, p, 1.0)
}

// similar lists targets of the same kind with almost the same name. A pod can
// also be named after its workload, and then the workload is meant. Without the
// right to list there is no suggestion.
func (c *run) similar(ctx context.Context, kind string, t model.ResourceRef) []string {
	names := map[string]bool{} // kind/name
	if kind == "pod" {
		pods, _ := c.listPods(ctx, t.Namespace)
		for i := range pods {
			p := &pods[i]
			if w := WorkloadName(p); w == t.Name && len(p.OwnerReferences) > 0 {
				if owner := workloadKind(p); owner != "" {
					return []string{owner + "/" + w}
				}
			}
			names["pod/"+p.Name] = true
		}
	} else {
		for _, n := range c.namesOf(ctx, kind, t.Namespace) {
			names[kind+"/"+n] = true
		}
	}
	type match struct {
		ref  string
		dist int
	}
	var close []match
	for ref := range names {
		name := ref[strings.Index(ref, "/")+1:]
		if d := distance(t.Name, name); d <= max(1, len(t.Name)/3) {
			close = append(close, match{ref, d})
		} else if len(t.Name) > 2 && (strings.HasPrefix(name, t.Name) || len(name) > 2 && strings.HasPrefix(t.Name, name+"-")) {
			close = append(close, match{ref, 100}) // web and web-frontend
		}
	}
	sort.Slice(close, func(i, j int) bool {
		if close[i].dist != close[j].dist {
			return close[i].dist < close[j].dist
		}
		return close[i].ref < close[j].ref
	})
	var out []string
	for i := 0; i < len(close) && i < maxSimilar; i++ {
		out = append(out, close[i].ref)
	}
	return out
}

// workloadKind is the kind of the workload a pod belongs to, or "".
func workloadKind(p *corev1.Pod) string {
	switch k := p.OwnerReferences[0].Kind; k {
	case "ReplicaSet":
		return "deployment"
	case "StatefulSet", "DaemonSet", "Job":
		return strings.ToLower(k)
	}
	return ""
}

func (c *run) namesOf(ctx context.Context, kind, ns string) []string {
	o := metav1.ListOptions{Limit: podListCap}
	var out []string
	add := func(m metav1.Object) { out = append(out, m.GetName()) }
	switch kind {
	case "deployment":
		if l, err := c.client.AppsV1().Deployments(ns).List(ctx, o); err == nil {
			for i := range l.Items {
				add(&l.Items[i])
			}
		}
	case "statefulset":
		if l, err := c.client.AppsV1().StatefulSets(ns).List(ctx, o); err == nil {
			for i := range l.Items {
				add(&l.Items[i])
			}
		}
	case "daemonset":
		if l, err := c.client.AppsV1().DaemonSets(ns).List(ctx, o); err == nil {
			for i := range l.Items {
				add(&l.Items[i])
			}
		}
	case "service":
		if l, err := c.client.CoreV1().Services(ns).List(ctx, o); err == nil {
			for i := range l.Items {
				add(&l.Items[i])
			}
		}
	case "job":
		if l, err := c.client.BatchV1().Jobs(ns).List(ctx, o); err == nil {
			for i := range l.Items {
				add(&l.Items[i])
			}
		}
	case "cronjob":
		if l, err := c.client.BatchV1().CronJobs(ns).List(ctx, o); err == nil {
			for i := range l.Items {
				add(&l.Items[i])
			}
		}
	case "ingress":
		if l, err := c.client.NetworkingV1().Ingresses(ns).List(ctx, o); err == nil {
			for i := range l.Items {
				add(&l.Items[i])
			}
		}
	case "hpa":
		l, _ := c.autoscalers(ctx, ns)
		for i := range l {
			add(&l[i])
		}
	case "namespace":
		if l, err := c.client.CoreV1().Namespaces().List(ctx, o); err == nil {
			for i := range l.Items {
				add(&l.Items[i])
			}
		}
	case "node":
		nodes, _ := c.allNodes(ctx)
		for i := range nodes {
			add(&nodes[i])
		}
	case "httproute", "gateway", "certificate":
		gvr := map[string]schema.GroupVersionResource{"httproute": httpRouteGVR, "gateway": gatewayGVR, "certificate": certificateGVR}[kind]
		l, _ := c.custom(ctx, gvr, ns)
		for i := range l {
			add(&l[i])
		}
	}
	return out
}

// distance counts the letters to add, drop, replace or swap with their neighbor.
func distance(a, b string) int {
	before, prev := []int(nil), make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], before[j-2]+1)
			}
		}
		before, prev = prev, cur
	}
	return prev[len(b)]
}

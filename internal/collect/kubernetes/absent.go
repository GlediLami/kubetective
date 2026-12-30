package kubernetes

import (
	"cmp"
	"context"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// absentName checks the name that the log of a pod waits for or cannot resolve. When no
// Service has it, that is a dependency which does not exist, and the settings of the pod
// can show where the name comes from.
func (c *run) absentName(ctx context.Context, pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef, logs, known []model.Observation) []model.Observation {
	if podReady(pod) || pod.Spec.HostNetwork && pod.Spec.DNSPolicy != corev1.DNSClusterFirstWithHostNet {
		return nil // the node resolves its names, and not the cluster
	}
	for _, l := range logs {
		if l.Kind != "log.snippet" {
			continue
		}
		host := analyze.AwaitedHost(analyze.PayloadStrings(l.Payload, "lines"))
		name, ns, ok := c.serviceHost(ctx, host, pod.Namespace)
		if !ok || slices.ContainsFunc(pod.Spec.HostAliases, func(a corev1.HostAlias) bool { return slices.Contains(a.Hostnames, host) }) {
			continue
		}
		services, err := c.servicesInNamespace(ctx, ns)
		if err != nil || slices.ContainsFunc(services, func(s corev1.Service) bool { return s.Name == name }) {
			continue
		}
		if slices.ContainsFunc(known, func(o model.Observation) bool {
			in, other := o.Payload["in_namespace"]
			return o.Kind == "dependency.state" && o.Payload["service"] == name && (in == ns || !other && ns == pod.Namespace)
		}) {
			continue
		}
		container, _ := l.Payload["container"].(string)
		p := map[string]any{"service": name, "in_namespace": ns, "exists": false, "ready_endpoints": 0, "total_endpoints": 0, "via_kind": "log", "looked_up": true, "via": "log of container " + container}
		if slices.ContainsFunc(pod.Spec.InitContainers, func(i corev1.Container) bool { return i.Name == container }) {
			p["via_kind"], p["via"] = "init", "init container "+container
		}
		c.whereNamed(ctx, pod, container, host, name, services, p)
		return []model.Observation{collect.NewObservation("dependency.state", ref, pod.CreationTimestamp.Time, res, p, 1.0)}
	}
	return nil
}

// whereNamed adds the setting behind a name that does not exist, and the names like it.
func (c *run) whereNamed(ctx context.Context, pod *corev1.Pod, container, host, name string, services []corev1.Service, p map[string]any) {
	if key, in := c.settingWith(ctx, pod, container, host); key != "" {
		p["setting"] = key
		if in != "" {
			p["configmap"] = in
		}
	}
	if s := similarServices(name, services, pod); len(s) > 0 {
		p["similar_services"] = s
	}
}

// serviceHost reads a host as the name of a Service. "db.shop" counts only when a
// namespace shop exists, because it can be a name outside of the cluster too.
func (c *run) serviceHost(ctx context.Context, host, ns string) (string, string, bool) {
	p := strings.Split(strings.Trim(host, "."), ".")
	i := slices.Index(p, "svc")
	switch {
	case host == "" || host == "localhost" || strings.ContainsAny(host, "[]<>:_"):
		return "", "", false
	case i >= 2:
		return p[i-2], p[i-1], true
	case len(p) == 1:
		return p[0], ns, strings.ContainsAny(p[0], "abcdefghijklmnopqrstuvwxyz") && p[0] != "kubernetes"
	case len(p) == 2 && !(analyze.Unreached{Target: host}).Outside():
		_, err := c.client.CoreV1().Namespaces().Get(ctx, p[1], metav1.GetOptions{})
		return p[0], p[1], err == nil
	}
	return "", "", false
}

// settingWith finds the setting that holds a host, first in the container that asked.
func (c *run) settingWith(ctx context.Context, pod *corev1.Pod, container, host string) (key, configMap string) {
	all := append(slices.Clone(pod.Spec.InitContainers), pod.Spec.Containers...)
	slices.SortStableFunc(all, func(a, b corev1.Container) int {
		return cmp.Compare(btoi(a.Name != container), btoi(b.Name != container))
	})
	holds := func(v string) bool { return mentions(withoutLogin(v), host, pod.Namespace, true) }
	for i := range all {
		for _, e := range all[i].Env {
			if holds(e.Value) {
				return e.Name, ""
			}
			if e.ValueFrom == nil || e.ValueFrom.ConfigMapKeyRef == nil {
				continue
			}
			if r := e.ValueFrom.ConfigMapKeyRef; holds(c.configMap(ctx, pod.Namespace, r.Name)[r.Key]) {
				return r.Key, r.Name
			}
		}
		for _, e := range all[i].EnvFrom {
			if e.ConfigMapRef == nil {
				continue
			}
			data := c.configMap(ctx, pod.Namespace, e.ConfigMapRef.Name)
			for _, k := range sortedKeysOf(data) {
				if holds(data[k]) {
					return k, e.ConfigMapRef.Name
				}
			}
		}
	}
	return "", ""
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func sortedKeysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// similarServices lists the Services with almost the same name, and those that share all
// of it up to the last dash: fulfil-db and fulfil-postgres. The one of the pod itself is
// not meant.
func similarServices(name string, services []corev1.Service, pod *corev1.Pod) []string {
	type match struct {
		name string
		dist int
	}
	var close []match
	stem := name[:strings.LastIndex(name, "-")+1]
	for i := range services {
		s := &services[i]
		if len(s.Spec.Selector) > 0 && labelsMatch(s.Spec.Selector, pod.Labels) && s.Namespace == pod.Namespace {
			continue
		}
		d := distance(name, s.Name)
		if d <= max(1, len(name)/3) || len(stem) > 3 && strings.HasPrefix(s.Name, stem) || strings.HasPrefix(s.Name, name+"-") {
			close = append(close, match{s.Name, d})
		}
	}
	slices.SortFunc(close, func(a, b match) int { return cmp.Or(cmp.Compare(a.dist, b.dist), strings.Compare(a.name, b.name)) })
	var out []string
	for i := 0; i < len(close) && i < maxSimilar; i++ {
		out = append(out, close[i].name)
	}
	return out
}

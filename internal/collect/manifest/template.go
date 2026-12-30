// Package manifest compares two versions of a workload and says what changed,
// without repeating anything that can hold a secret.
package manifest

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// TemplateDiff lists what differs between two pod templates. Env values,
// commands and arguments can hold a password, so only the fact that they
// changed is kept.
func TemplateDiff(a, b *corev1.PodTemplateSpec) []map[string]any {
	var out []map[string]any
	add := func(container, field, from, to string) {
		out = append(out, map[string]any{"container": container, "field": field, "from": from, "to": to})
	}
	// security names the settings that differ. One that is not in the list still counts.
	security := func(container string, before, after [][2]string) {
		named := false
		for i := range after {
			if x, y := before[i][1], after[i][1]; x != y {
				add(container, "security context", after[i][0]+" "+x, y)
				named = true
			}
		}
		if !named {
			add(container, "security context", "", "")
		}
	}
	compare := func(before, after []corev1.Container) {
		old := map[string]*corev1.Container{}
		for i := range before {
			old[before[i].Name] = &before[i]
		}
		for i := range after {
			n := &after[i]
			o := old[n.Name]
			delete(old, n.Name)
			if o == nil {
				add(n.Name, "container added", "", "")
				continue
			}
			if o.Image != n.Image {
				out = append(out, map[string]any{"container": n.Name, "field": "image", "image_from": o.Image, "image_to": n.Image})
			}
			for _, res := range []corev1.ResourceName{corev1.ResourceMemory, corev1.ResourceCPU} {
				if x, y := quantity(o.Resources.Limits, res), quantity(n.Resources.Limits, res); x != y {
					add(n.Name, string(res)+" limit", x, y)
				}
				if x, y := quantity(o.Resources.Requests, res), quantity(n.Resources.Requests, res); x != y {
					add(n.Name, string(res)+" request", x, y)
				}
			}
			for _, name := range changedEnv(o.Env, n.Env) {
				out = append(out, map[string]any{"container": n.Name, "field": "env", "env": name})
			}
			if !reflect.DeepEqual(o.EnvFrom, n.EnvFrom) {
				add(n.Name, "env sources", "", "")
			}
			if !reflect.DeepEqual(o.Command, n.Command) || !reflect.DeepEqual(o.Args, n.Args) {
				add(n.Name, "command or arguments", "", "")
			}
			if !reflect.DeepEqual(o.LivenessProbe, n.LivenessProbe) || !reflect.DeepEqual(o.ReadinessProbe, n.ReadinessProbe) || !reflect.DeepEqual(o.StartupProbe, n.StartupProbe) {
				from, to := probeChange(o, n)
				add(n.Name, "probes", from, to)
			}
			if !reflect.DeepEqual(o.Ports, n.Ports) {
				add(n.Name, "ports", "", "")
			}
			if !reflect.DeepEqual(o.VolumeMounts, n.VolumeMounts) {
				add(n.Name, "volume mounts", "", "")
			}
			if !reflect.DeepEqual(o.SecurityContext, n.SecurityContext) {
				security(n.Name, containerSecurity(o.SecurityContext), containerSecurity(n.SecurityContext))
			}
		}
		for i := range before {
			if old[before[i].Name] != nil {
				add(before[i].Name, "container removed", "", "")
			}
		}
	}
	compare(a.Spec.InitContainers, b.Spec.InitContainers)
	compare(a.Spec.Containers, b.Spec.Containers)
	if !reflect.DeepEqual(a.Spec.SecurityContext, b.Spec.SecurityContext) {
		security("", podSecurity(a.Spec.SecurityContext), podSecurity(b.Spec.SecurityContext))
	}
	if !reflect.DeepEqual(a.Spec.Volumes, b.Spec.Volumes) {
		add("", "volumes", "", "")
	}
	if !reflect.DeepEqual(a.Spec.NodeSelector, b.Spec.NodeSelector) || !reflect.DeepEqual(a.Spec.Affinity, b.Spec.Affinity) || !reflect.DeepEqual(a.Spec.Tolerations, b.Spec.Tolerations) {
		add("", "scheduling rules", "", "")
	}
	if a.Spec.ServiceAccountName != b.Spec.ServiceAccountName {
		add("", "service account", "", "")
	}
	return out
}

func containerSecurity(s *corev1.SecurityContext) [][2]string {
	if s == nil {
		s = &corev1.SecurityContext{}
	}
	return [][2]string{{"readOnlyRootFilesystem", value(s.ReadOnlyRootFilesystem)}, {"runAsUser", value(s.RunAsUser)}, {"runAsGroup", value(s.RunAsGroup)},
		{"runAsNonRoot", value(s.RunAsNonRoot)}, {"privileged", value(s.Privileged)}, {"allowPrivilegeEscalation", value(s.AllowPrivilegeEscalation)}}
}

func podSecurity(s *corev1.PodSecurityContext) [][2]string {
	if s == nil {
		s = &corev1.PodSecurityContext{}
	}
	return [][2]string{{"runAsUser", value(s.RunAsUser)}, {"runAsGroup", value(s.RunAsGroup)}, {"runAsNonRoot", value(s.RunAsNonRoot)}, {"fsGroup", value(s.FSGroup)}}
}

func value[T any](p *T) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprint(*p)
}

func quantity(l corev1.ResourceList, name corev1.ResourceName) string {
	if q, ok := l[name]; ok {
		return q.String()
	}
	return "none"
}

// changedEnv names the variables that were added, removed or changed.
func changedEnv(a, b []corev1.EnvVar) []string {
	old := map[string]corev1.EnvVar{}
	for _, e := range a {
		old[e.Name] = e
	}
	var out []string
	for _, e := range b {
		if o, ok := old[e.Name]; !ok || !reflect.DeepEqual(o, e) {
			out = append(out, e.Name)
		}
		delete(old, e.Name)
	}
	for name := range old {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// probeChange names the first HTTP probe that asks something else now, like
// "readiness /healthz:8080". Commands are left out, because they can hold a password.
func probeChange(o, n *corev1.Container) (from, to string) {
	for _, p := range []struct {
		name string
		a, b *corev1.Probe
	}{{"startup", o.StartupProbe, n.StartupProbe}, {"liveness", o.LivenessProbe, n.LivenessProbe}, {"readiness", o.ReadinessProbe, n.ReadinessProbe}} {
		if x, y := httpProbe(p.a), httpProbe(p.b); x != y {
			return p.name + " " + x, p.name + " " + y
		}
	}
	return "", ""
}

func httpProbe(p *corev1.Probe) string {
	if p == nil || p.HTTPGet == nil {
		return "none"
	}
	path, _, _ := strings.Cut(p.HTTPGet.Path, "?")
	return path + ":" + p.HTTPGet.Port.String()
}

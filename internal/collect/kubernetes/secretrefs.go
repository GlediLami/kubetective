package kubernetes

import (
	"context"
	"regexp"

	corev1 "k8s.io/api/core/v1"
)

// loginRE matches the name of a setting that holds a password. A file has only its path.
var loginRE = regexp.MustCompile(`(?i)pass|pwd|secret|cred|auth`)

// secretRefs says which settings of a container come from which key of which Secret. Only
// the names are read, from the spec of the pod. The Secret itself is never read.
func secretRefs(pod *corev1.Pod, ctr *corev1.Container) []any {
	var out []any
	for _, e := range ctr.Env {
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
			r := e.ValueFrom.SecretKeyRef
			out = append(out, map[string]any{"setting": e.Name, "object_name": r.Name, "key": r.Key})
		}
	}
	for _, e := range ctr.EnvFrom {
		if e.SecretRef != nil {
			out = append(out, map[string]any{"object_name": e.SecretRef.Name})
		}
	}
	for _, m := range ctr.VolumeMounts {
		for _, s := range configSources(pod, m.Name) {
			if s.kind == "Secret" {
				out = append(out, map[string]any{"path": m.MountPath, "object_name": s.name})
			}
		}
	}
	return out
}

// behindService adds the workload behind a Service and its settings that hold a password.
// When a login is refused, the two sides do not agree.
func (c *run) behindService(ctx context.Context, svc *corev1.Service, payload map[string]any) {
	for _, p := range c.podsSelectedBy(ctx, svc) {
		var refs []any
		for i := range p.Spec.Containers {
			for _, r := range secretRefs(p, &p.Spec.Containers[i]) {
				m := r.(map[string]any)
				if s, _ := m["setting"].(string); s == "" || loginRE.MatchString(s) {
					refs = append(refs, r)
				}
			}
		}
		if len(p.OwnerReferences) > 0 {
			payload["backend_kind"], payload["backend"] = workloadKind(p), WorkloadName(p)
		}
		// The image says what kind of server it is.
		if len(p.Spec.Containers) > 0 {
			payload["backend_image"] = p.Spec.Containers[0].Image
		}
		if len(refs) > 0 {
			payload["backend_secrets"] = refs
		}
		return
	}
}

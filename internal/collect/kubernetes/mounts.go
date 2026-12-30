package kubernetes

import (
	"context"
	"path"
	"sort"

	corev1 "k8s.io/api/core/v1"
)

// maxMountedFiles bounds how many files of one mount a record names.
const maxMountedFiles = 20

// configMounts says which files of a container come from a ConfigMap or a Secret. The
// values are not recorded, and of a Secret only its name is known.
func (c *run) configMounts(ctx context.Context, pod *corev1.Pod, ctr *corev1.Container) []any {
	var out []any
	for _, m := range ctr.VolumeMounts {
		for _, s := range configSources(pod, m.Name) {
			fact := map[string]any{"path": m.MountPath, "object_kind": s.kind, "object_name": s.name}
			var keys []string
			if s.kind == "ConfigMap" {
				for k := range c.configMap(ctx, pod.Namespace, s.name) {
					keys = append(keys, k)
				}
			}
			at := map[string]string{} // the path in the volume to the key
			for _, k := range keys {
				at[k] = k
			}
			if len(s.items) > 0 {
				at = map[string]string{}
				for _, i := range s.items {
					at[i.Path] = i.Key
				}
			}
			var paths []string
			for p := range at {
				paths = append(paths, p)
			}
			sort.Strings(paths)
			var files []any
			for _, p := range paths {
				file := path.Join(m.MountPath, p)
				if m.SubPath != "" {
					if p != m.SubPath {
						continue
					}
					file = m.MountPath
				}
				if len(files) < maxMountedFiles {
					files = append(files, map[string]any{"path": file, "key": at[p]})
				}
			}
			if m.SubPath != "" {
				fact["single_file"] = true
				if len(files) == 0 {
					files = []any{map[string]any{"path": m.MountPath, "key": m.SubPath}}
				}
			}
			// A cut list would make a key look missing.
			if len(paths) > maxMountedFiles {
				fact["single_file"] = true
			}
			if len(files) > 0 {
				fact["files"] = files
			}
			out = append(out, fact)
		}
	}
	return out
}

type configSource struct {
	kind, name string
	items      []corev1.KeyToPath
}

func configSources(pod *corev1.Pod, volume string) []configSource {
	var out []configSource
	note := func(kind, name string, items []corev1.KeyToPath) {
		if name != "" && name != rootCAConfigMap {
			out = append(out, configSource{kind, name, items})
		}
	}
	for _, v := range pod.Spec.Volumes {
		if v.Name != volume {
			continue
		}
		if v.ConfigMap != nil {
			note("ConfigMap", v.ConfigMap.Name, v.ConfigMap.Items)
		}
		if v.Secret != nil {
			note("Secret", v.Secret.SecretName, v.Secret.Items)
		}
		if v.Projected != nil {
			for _, s := range v.Projected.Sources {
				if s.ConfigMap != nil {
					note("ConfigMap", s.ConfigMap.Name, s.ConfigMap.Items)
				}
				if s.Secret != nil {
					note("Secret", s.Secret.Name, s.Secret.Items)
				}
			}
		}
	}
	return out
}

// volumePaths are the places where a container with a read-only root can write.
func volumePaths(pod *corev1.Pod, ctr *corev1.Container) []any {
	var out []any
	for _, m := range ctr.VolumeMounts {
		if len(configSources(pod, m.Name)) == 0 {
			out = append(out, m.MountPath)
		}
	}
	return out
}

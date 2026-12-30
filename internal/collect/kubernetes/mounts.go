package kubernetes

import (
	"context"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// mountObservations say what is behind the paths of the containers whose log is
// about a full disk, and whether their claims can grow. Nothing is read for other
// pods.
func (c *run) mountObservations(ctx context.Context, pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef, logs []model.Observation) []model.Observation {
	var out []model.Observation
	claims := map[string]bool{}
	for _, ctr := range slices.Concat(pod.Spec.InitContainers, pod.Spec.Containers) {
		i := slices.IndexFunc(logs, func(o model.Observation) bool {
			return o.Payload["container"] == ctr.Name && analyze.SaysDiskFull(o)
		})
		if i < 0 {
			continue
		}
		var paths []string
		for _, m := range ctr.VolumeMounts {
			paths = append(paths, m.MountPath)
		}
		// Compared here, because a record that is shared may hold other paths.
		sign, _ := analyze.LastDiskLine(analyze.PayloadStrings(logs[i].Payload, "lines"))
		at, ok := analyze.MountAbove(paths, sign.Paths)
		mounts := []map[string]any{}
		for _, m := range ctr.VolumeMounts {
			v := volumeNamed(pod, m.Name)
			if v == nil || m.ReadOnly {
				continue
			}
			f := volumeFacts(pod, v)
			f["mount_path"], f["volume"] = m.MountPath, m.Name
			if n, _ := f["claim"].(string); n != "" {
				claims[n] = true
			}
			if ok && at == m.MountPath {
				f["written"] = true
			}
			mounts = append(mounts, f)
		}
		out = append(out, collect.NewObservation("container.mounts", ref, pod.CreationTimestamp.Time, res,
			map[string]any{"container": ctr.Name, "image": ctr.Image, "node": pod.Spec.NodeName, "mounts": mounts, "outside_volumes": ok && at == ""}, 1.0))
	}
	for _, name := range sortedNames(claims) {
		if o, ok := c.claimClass(ctx, pod.Namespace, name); ok {
			out = append(out, o)
		}
	}
	return out
}

func volumeNamed(pod *corev1.Pod, name string) *corev1.Volume {
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Name == name {
			return &pod.Spec.Volumes[i]
		}
	}
	return nil
}

// volumeFacts says where the data of a volume is: claim, emptydir, hostpath or
// other.
func volumeFacts(pod *corev1.Pod, v *corev1.Volume) map[string]any {
	switch {
	case v.PersistentVolumeClaim != nil:
		return map[string]any{"backing": "claim", "claim": v.PersistentVolumeClaim.ClaimName}
	case v.Ephemeral != nil:
		return map[string]any{"backing": "claim", "claim": pod.Name + "-" + v.Name}
	case v.HostPath != nil:
		return map[string]any{"backing": "hostpath"}
	case v.EmptyDir != nil:
		p := map[string]any{"backing": "emptydir", "memory": v.EmptyDir.Medium == corev1.StorageMediumMemory}
		if l := v.EmptyDir.SizeLimit; l != nil && !l.IsZero() {
			p["size_limit"] = l.String()
		}
		return p
	}
	return map[string]any{"backing": "other"}
}

// claimClass reads whether the storage class of a claim lets it grow.
func (c *run) claimClass(ctx context.Context, ns, name string) (model.Observation, bool) {
	pvc, err := c.client.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, metav1.GetOptions{})
	c.unread(err, "persistentvolumeclaims", ns)
	if err != nil {
		return model.Observation{}, false
	}
	p := map[string]any{"capacity": pvc.Status.Capacity.Storage().String()}
	if n := pvc.Spec.StorageClassName; n != nil && *n != "" {
		p["storage_class"] = *n
		sc, err := c.client.StorageV1().StorageClasses().Get(ctx, *n, metav1.GetOptions{})
		c.unread(err, "storageclasses", "")
		if err == nil {
			p["expandable"] = sc.AllowVolumeExpansion != nil && *sc.AllowVolumeExpansion
		}
	}
	return collect.NewObservation("claim.storage", model.SourceRef{System: "k8s", Query: "GET persistentvolumeclaims/" + name}, pvc.CreationTimestamp.Time,
		model.ResourceRef{Kind: "pvc", Namespace: ns, Name: name}, p, 1.0), true
}

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

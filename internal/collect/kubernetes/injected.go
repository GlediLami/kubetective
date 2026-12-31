package kubernetes

import (
	"context"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// A pod can hold settings that nobody wrote into its workload. A LimitRange, a
// VerticalPodAutoscaler or a webhook puts them in when the pod is made. The owner of
// the workload cannot know them, so the record says which ones they are.

// injection is one setting of a pod that the template of its workload does not have.
type injection struct {
	field, by, name string
	changed         bool // the template has another value
}

func (i injection) fact() map[string]any {
	m := map[string]any{"field": i.field}
	if i.by != "" {
		m["by_kind"] = i.by
	}
	if i.name != "" {
		m["by_name"] = i.name
	}
	if i.changed {
		m["changed"] = true
	}
	return m
}

// templateOf is the pod template that a pod was made from, or nil when it is not known.
func (c *run) templateOf(ctx context.Context, pod *corev1.Pod) *corev1.PodTemplateSpec {
	if len(pod.OwnerReferences) == 0 {
		return nil
	}
	o, ns := pod.OwnerReferences[0], pod.Namespace
	key := o.Kind + "/" + ns + "/" + o.Name + "/" + RevisionHash(pod)
	if t, ok := c.templates[key]; ok {
		return t
	}
	var t *corev1.PodTemplateSpec
	switch o.Kind {
	case "ReplicaSet":
		if i := slices.IndexFunc(c.sets[ns], func(rs appsv1.ReplicaSet) bool { return rs.Name == o.Name }); i >= 0 {
			t = &c.sets[ns][i].Spec.Template
		} else if rs, err := c.client.AppsV1().ReplicaSets(ns).Get(ctx, o.Name, metav1.GetOptions{}); err == nil {
			t = &rs.Spec.Template
		}
	case "Job":
		if job, err := c.client.BatchV1().Jobs(ns).Get(ctx, o.Name, metav1.GetOptions{}); err == nil {
			t = &job.Spec.Template
		}
	case "StatefulSet", "DaemonSet":
		c.newestRevisions(ctx, o.UID, o.Kind, model.ResourceRef{Kind: strings.ToLower(o.Kind), Namespace: ns, Name: o.Name}) // fills the cache
		for i := range c.revisions[ns] {
			r := &c.revisions[ns][i]
			if ownedBy(r.OwnerReferences, o.Kind, o.UID) && strings.TrimPrefix(r.Name, o.Name+"-") == RevisionHash(pod) {
				t, _ = revisionTemplate(r)
			}
		}
	}
	// Every real template has a container. What the refused reads hide is noted where
	// the owner is read.
	if t != nil && len(t.Spec.Containers) == 0 {
		t = nil
	}
	c.templates[key] = t
	return t
}

func containerIn(t *corev1.PodTemplateSpec, name string) *corev1.Container {
	for _, l := range [][]corev1.Container{t.Spec.InitContainers, t.Spec.Containers} {
		for i := range l {
			if l[i].Name == name {
				return &l[i]
			}
		}
	}
	return nil
}

// measured are the resources whose limits and requests can break a pod.
var measured = []corev1.ResourceName{corev1.ResourceMemory, corev1.ResourceCPU, corev1.ResourceEphemeralStorage}

// injections lists the settings of a container that its workload does not set.
func (c *run) injections(ctx context.Context, pod *corev1.Pod, ctr *corev1.Container) []any {
	t := c.templateOf(ctx, pod)
	var list []injection
	if t == nil {
		// The mark of the LimitRanger says it for a pod without a workload too.
		for field := range ranged(pod, ctr.Name) {
			list = append(list, injection{field: field, by: "LimitRange"})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].field < list[j].field })
	} else if own := containerIn(t, ctr.Name); own == nil {
		list = append(list, injection{field: "container"})
	} else {
		list = differences(own, ctr, runsAsNonRoot(&t.Spec, own), runsAsNonRoot(&pod.Spec, ctr))
	}
	marks, vpa := ranged(pod, ctr.Name), scalerOf(pod)
	var out []any
	for _, i := range list {
		switch {
		case marks[i.field]:
			i.by, i.name = "LimitRange", c.limitRange(ctx, pod.Namespace, i.field, ctr)
		case vpa != "" && (strings.HasSuffix(i.field, " limit") || strings.HasSuffix(i.field, " request")):
			i.by, i.name = "VerticalPodAutoscaler", vpa
		}
		out = append(out, i.fact())
	}
	return out
}

func differences(own, got *corev1.Container, wantNonRoot, nonRoot bool) []injection {
	var out []injection
	add := func(field string, differs, changed bool) {
		if differs {
			out = append(out, injection{field: field, changed: changed})
		}
	}
	for _, name := range measured {
		limit, limited := own.Resources.Limits[name]
		if q, ok := got.Resources.Limits[name]; ok {
			add(string(name)+" limit", !limited || q.Cmp(limit) != 0, limited)
		}
		request, asked := own.Resources.Requests[name]
		if q, ok := got.Resources.Requests[name]; ok {
			// The API server copies a limit into a request that is not set.
			if !asked && limited {
				request, asked = limit, true
			}
			add(string(name)+" request", !asked || q.Cmp(request) != 0, asked)
		}
	}
	add("image", own.Image != got.Image, true)
	add("command", !reflect.DeepEqual(own.Command, got.Command) || !reflect.DeepEqual(own.Args, got.Args), true)
	add("readOnlyRootFilesystem", readOnlyRoot(got) && !readOnlyRoot(own), false)
	add("runAsNonRoot", nonRoot && !wantNonRoot, false)
	return out
}

func readOnlyRoot(ctr *corev1.Container) bool {
	s := ctr.SecurityContext
	return s != nil && s.ReadOnlyRootFilesystem != nil && *s.ReadOnlyRootFilesystem
}

func runsAsNonRoot(spec *corev1.PodSpec, ctr *corev1.Container) bool {
	if s := ctr.SecurityContext; s != nil && s.RunAsNonRoot != nil {
		return *s.RunAsNonRoot
	}
	s := spec.SecurityContext
	return s != nil && s.RunAsNonRoot != nil && *s.RunAsNonRoot
}

// rangedRE is one part of the annotation, like "cpu, memory limit for container app".
var rangedRE = regexp.MustCompile(`([\w./, -]+) (limit|request) for (?:init )?container ([\w.-]+)`)

// ranged returns the fields of a container that the LimitRanger says it set.
func ranged(pod *corev1.Pod, container string) map[string]bool {
	out := map[string]bool{}
	_, text, _ := strings.Cut(pod.Annotations["kubernetes.io/limit-ranger"], ":")
	for _, part := range strings.Split(text, ";") {
		m := rangedRE.FindStringSubmatch(part)
		if m == nil || m[3] != container {
			continue
		}
		for _, r := range strings.Split(m[1], ",") {
			out[strings.TrimSpace(r)+" "+m[2]] = true
		}
	}
	return out
}

var updatedByRE = regexp.MustCompile(`updated by ([a-z0-9][a-z0-9.-]*)`)

// scalerOf is the VerticalPodAutoscaler that changed the pod when it was made.
func scalerOf(pod *corev1.Pod) string {
	if m := updatedByRE.FindStringSubmatch(pod.Annotations["vpaUpdates"]); m != nil {
		return m[1]
	}
	return ""
}

// limitRange names the LimitRange whose default the container has. It is empty when
// they cannot be read, or when more than one fits.
func (c *run) limitRange(ctx context.Context, ns, field string, ctr *corev1.Container) string {
	items, ok := c.limitRanges[ns]
	if !ok {
		list, err := collect.List(ctx, "limitranges/"+ns, func() (*corev1.LimitRangeList, error) {
			return c.client.CoreV1().LimitRanges(ns).List(ctx, metav1.ListOptions{})
		})
		if err == nil {
			items = list.Items
		}
		c.unreadFor(err, "limitranges", ns, lost("limitranges"), needTrouble)
		c.limitRanges[ns] = items
	}
	resource, what, _ := strings.Cut(field, " ")
	have := ctr.Resources.Limits[corev1.ResourceName(resource)]
	if what == "request" {
		have = ctr.Resources.Requests[corev1.ResourceName(resource)]
	}
	found := ""
	for i := range items {
		for _, l := range items[i].Spec.Limits {
			values := l.Default
			if what == "request" {
				values = l.DefaultRequest
			}
			if q, set := values[corev1.ResourceName(resource)]; l.Type == corev1.LimitTypeContainer && set && q.Cmp(have) == 0 {
				if found != "" && found != items[i].Name {
					return ""
				}
				found = items[i].Name
			}
		}
	}
	return found
}

// injectedRefs lists the ConfigMaps and Secrets that the pod asks for and its workload
// does not.
func (c *run) injectedRefs(ctx context.Context, pod *corev1.Pod) []any {
	t := c.templateOf(ctx, pod)
	if t == nil {
		return nil
	}
	own := refsOf(&t.Spec)
	var out []any
	for _, r := range sortedKeys(refsOf(&pod.Spec)) {
		if kind, name, _ := strings.Cut(r, "/"); !own[r] {
			out = append(out, map[string]any{"object_kind": kind, "object_name": name})
		}
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// refsOf names the ConfigMaps and Secrets of a pod spec, as ConfigMap/name. The token
// volume that Kubernetes adds to every pod is no setting of anybody.
func refsOf(spec *corev1.PodSpec) map[string]bool {
	out := map[string]bool{}
	note := func(kind, name string) {
		if name != "" && name != rootCAConfigMap {
			out[kind+"/"+name] = true
		}
	}
	for _, v := range spec.Volumes {
		if v.ConfigMap != nil {
			note("ConfigMap", v.ConfigMap.Name)
		}
		if v.Secret != nil {
			note("Secret", v.Secret.SecretName)
		}
		if v.Projected != nil {
			for _, s := range v.Projected.Sources {
				if s.ConfigMap != nil {
					note("ConfigMap", s.ConfigMap.Name)
				}
				if s.Secret != nil {
					note("Secret", s.Secret.Name)
				}
			}
		}
	}
	for _, list := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for _, ctr := range list {
			for _, e := range ctr.EnvFrom {
				if e.ConfigMapRef != nil {
					note("ConfigMap", e.ConfigMapRef.Name)
				}
				if e.SecretRef != nil {
					note("Secret", e.SecretRef.Name)
				}
			}
			for _, e := range ctr.Env {
				if e.ValueFrom != nil && e.ValueFrom.ConfigMapKeyRef != nil {
					note("ConfigMap", e.ValueFrom.ConfigMapKeyRef.Name)
				}
				if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
					note("Secret", e.ValueFrom.SecretKeyRef.Name)
				}
			}
		}
	}
	return out
}

// unsetResources lists the limits and requests that no container of a template sets.
// Only a pod that could not be made needs it, because no pod shows them.
func unsetResources(t *corev1.PodTemplateSpec) []any {
	var out []any
	if len(t.Spec.Containers) == 0 {
		return nil
	}
	for _, name := range measured {
		limit, request := false, false
		for i := range t.Spec.Containers {
			r := t.Spec.Containers[i].Resources
			_, l := r.Limits[name]
			_, q := r.Requests[name]
			limit, request = limit || l, request || q || l
		}
		if !limit {
			out = append(out, string(name)+" limit")
		}
		if !request {
			out = append(out, string(name)+" request")
		}
	}
	return out
}

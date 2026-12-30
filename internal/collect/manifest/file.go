package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/redact"
)

const (
	// maxDocs and maxValues bound the work for one file.
	maxDocs   = 200
	maxValues = 5000
	// maxChanges bounds what one file contributes to a record.
	maxChanges = 20
)

// Diff is what a commit changed in one manifest file, for one workload.
type Diff struct {
	Changes []map[string]any
	// Read is false when neither version holds anything that can be compared,
	// for example a Helm template. An empty list of changes means nothing then.
	Read bool
	// Workload is set when the file defines the workload itself.
	Workload bool
}

type object struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec json.RawMessage            `json:"spec"`
	Data map[string]json.RawMessage `json:"data"`
}

type workloadSpec struct {
	Replicas    *int32                 `json:"replicas"`
	Template    corev1.PodTemplateSpec `json:"template"`
	JobTemplate struct {
		Spec struct {
			Template corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	} `json:"jobTemplate"`
}

// file is one parsed version of a manifest file.
type file struct {
	objects map[string]object // kind/name
	values  map[string]string // flat paths of documents that are not objects
	order   []string
	ok      bool
}

// Compare reads two versions of a YAML file. names are the workloads of
// interest, in lower case. An object that names another namespace is skipped,
// because prod and staging often live in one repository.
func Compare(before, after []byte, names map[string]bool, namespace string) Diff {
	a, b := parse(before, namespace), parse(after, namespace)
	d := Diff{Read: a.ok && b.ok}
	if !d.Read {
		return d
	}
	seen := map[string]bool{}
	for _, key := range append(append([]string{}, b.order...), a.order...) {
		if seen[key] {
			continue
		}
		seen[key] = true
		x, hadX := a.objects[key]
		y, hasY := b.objects[key]
		o := y
		if !hasY {
			o = x
		}
		switch strings.ToLower(o.Kind) {
		case "deployment", "statefulset", "daemonset", "job", "cronjob", "pod", "replicaset":
			if !names[strings.ToLower(o.Metadata.Name)] {
				continue
			}
			d.Workload = true
			d.Changes = append(d.Changes, workloadDiff(x, y, hadX, hasY)...)
		case "configmap":
			for _, k := range changedKeys(x.Data, y.Data) {
				d.Changes = append(d.Changes, map[string]any{"field": "config key", "key": k, "configmap": o.Metadata.Name})
			}
		}
	}
	d.Changes = append(d.Changes, valueDiff(a.values, b.values)...)
	if len(d.Changes) > maxChanges {
		d.Changes = d.Changes[:maxChanges]
	}
	return d
}

func parse(raw []byte, namespace string) file {
	f := file{objects: map[string]object{}, values: map[string]string{}}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for n := 0; n < maxDocs; n++ {
		var doc any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			f.ok = true
			return f
		}
		if err != nil {
			return f // a template, or broken YAML
		}
		m, isMap := doc.(map[string]any)
		if !isMap {
			continue
		}
		if m["kind"] == nil || m["apiVersion"] == nil || m["kind"] == "Kustomization" {
			flatten("", m, f.values)
			continue
		}
		b, err := json.Marshal(m)
		if err != nil {
			continue
		}
		var o object
		if json.Unmarshal(b, &o) != nil || (o.Metadata.Namespace != "" && namespace != "" && o.Metadata.Namespace != namespace) {
			continue
		}
		key := strings.ToLower(o.Kind + "/" + o.Metadata.Name)
		if _, dup := f.objects[key]; !dup {
			f.order = append(f.order, key)
		}
		f.objects[key] = o
	}
	f.ok = true
	return f
}

func workloadDiff(x, y object, hadX, hasY bool) []map[string]any {
	if !hadX {
		return []map[string]any{{"field": "workload added"}}
	}
	if !hasY {
		return []map[string]any{{"field": "workload removed"}}
	}
	tx, rx, okx := template(x)
	ty, ry, oky := template(y)
	if !okx || !oky {
		return []map[string]any{{"field": "workload"}}
	}
	out := TemplateDiff(&tx, &ty)
	if rx != ry {
		out = append(out, map[string]any{"field": "replicas", "from": rx, "to": ry})
	}
	return out
}

// template returns the pod template and the replica count of a workload.
func template(o object) (t corev1.PodTemplateSpec, replicas string, ok bool) {
	if strings.EqualFold(o.Kind, "pod") {
		return t, "", len(o.Spec) == 0 || json.Unmarshal(o.Spec, &t.Spec) == nil
	}
	var s workloadSpec
	if len(o.Spec) > 0 && json.Unmarshal(o.Spec, &s) != nil {
		return t, "", false
	}
	if s.Replicas != nil {
		replicas = fmt.Sprint(*s.Replicas)
	}
	if strings.EqualFold(o.Kind, "cronjob") {
		return s.JobTemplate.Spec.Template, replicas, true
	}
	return s.Template, replicas, true
}

func changedKeys(a, b map[string]json.RawMessage) []string {
	var out []string
	for k, v := range b {
		if old, ok := a[k]; !ok || !bytes.Equal(old, v) {
			out = append(out, k)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// flatten turns nested values into paths. Elements of a list are named by their
// "name", as in a list of images, so a new first element does not shift them all.
func flatten(prefix string, v any, out map[string]string) {
	if len(out) >= maxValues {
		return
	}
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			flatten(p, x, out)
		}
	case []any:
		for i, x := range t {
			id := fmt.Sprint(i)
			if m, ok := x.(map[string]any); ok {
				if n, ok := m["name"].(string); ok {
					id = n
				}
			}
			flatten(prefix+"["+id+"]", x, out)
		}
	default:
		out[prefix] = fmt.Sprint(v)
	}
}

// shownRE lists the settings whose values are kept. Any other value in a values
// file could be a password, so only its path is.
var shownRE = regexp.MustCompile(`(?i)(^|\.)(memory|cpu|image|tag|newTag|newName|digest|repository|replicas|replicaCount|minReplicas|maxReplicas|port|targetPort|containerPort|servicePort|[a-z]*Seconds|failureThreshold|successThreshold|storage|ephemeral-storage)$`)

func valueDiff(a, b map[string]string) []map[string]any {
	paths := map[string]bool{}
	for p, v := range b {
		if old, ok := a[p]; !ok || old != v {
			paths[p] = true
		}
	}
	for p := range a {
		if _, ok := b[p]; !ok {
			paths[p] = true
		}
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)
	var out []map[string]any
	for _, p := range sorted {
		c := map[string]any{"field": fieldOf(p), "path": p}
		if shownRE.MatchString(p) {
			from, to := "from", "to"
			if c["field"] == "image" { // the names that "scenario sanitize" replaces
				from, to = "image_from", "image_to"
			}
			c[from], c[to] = shown(a, p), shown(b, p)
		}
		out = append(out, c)
	}
	return out
}

func shown(m map[string]string, p string) string {
	v, ok := m[p]
	if !ok {
		return "none"
	}
	v = redact.Credentials(v) // before the cut, which can hide what a password looks like
	if r := []rune(v); len(r) > 80 {
		v = string(r[:80]) + "…"
	}
	return redact.Scrub(v)
}

// fieldOf maps a path in a values file to the setting it usually stands for.
func fieldOf(p string) string {
	l := strings.ToLower(p)
	last := l[strings.LastIndex(l, ".")+1:]
	switch {
	case strings.HasSuffix(l, "limits.memory"):
		return "memory limit"
	case strings.HasSuffix(l, "limits.cpu"):
		return "cpu limit"
	case strings.HasSuffix(l, "requests.memory"):
		return "memory request"
	case strings.HasSuffix(l, "requests.cpu"):
		return "cpu request"
	case last == "image", last == "tag", last == "newtag", last == "newname", last == "digest", last == "repository":
		return "image"
	case strings.Contains(l, "probe"):
		return "probes"
	case strings.HasPrefix(last, "replica"):
		return "replicas"
	case strings.Contains(l, "nodeselector"), strings.Contains(l, "affinity"), strings.Contains(l, "tolerations"):
		return "scheduling rules"
	}
	return "value"
}

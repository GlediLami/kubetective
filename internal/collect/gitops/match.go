package gitops

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// How a GitOps object is matched to the target. A shared namespace or a similar
// name is no evidence. One of these is, best first:
//
//   - the object lists the workload: status.resources of an Argo CD Application,
//     status.inventory of a Flux object
//   - the workload names the object: the labels of Flux, the tracking id or the
//     instance label of Argo CD
//   - the workload belongs to the Helm release that a HelmRelease made

const (
	trackingID    = "argocd.argoproj.io/tracking-id"
	instanceLabel = "argocd.argoproj.io/instance"
)

type match struct {
	by      string
	objects []*object // what of the target it manages
}

func (m match) payload(p map[string]any) map[string]any {
	names := map[string]string{}
	context := true
	for _, o := range m.objects {
		context = context && o.beside
	}
	for _, o := range m.objects {
		if o.beside == context {
			names[o.name] = ""
		}
	}
	p["match"], p["workloads"] = m.by, sortedKeys(names)
	if context {
		p["context"] = true
	}
	return p
}

func argocdMatch(app *unstructured.Unstructured, objects []*object) match {
	listed, _, _ := unstructured.NestedSlice(app.Object, "status", "resources")
	byList, byMark := match{by: "status.resources"}, match{by: "tracking"}
	here := deploysHere(app)
	for _, o := range objects {
		marked := o.trackedBy(app)
		if marked && len(listed) == 0 {
			byMark.objects = append(byMark.objects, o)
		}
		// An app for another cluster can list a workload with the same name.
		if !here && !marked {
			continue
		}
		for _, x := range listed {
			e, _ := x.(map[string]any)
			if o.is(str(e, "group"), str(e, "kind"), str(e, "namespace"), str(e, "name")) {
				byList.objects = append(byList.objects, o)
				break
			}
		}
	}
	if len(byList.objects) > 0 {
		return byList
	}
	return byMark
}

// trackedBy reports whether Argo CD marked the object as part of the app. The
// label app.kubernetes.io/instance does not count: Helm charts set it too, to a
// release name. Where Argo CD tracks with it, status.resources has the answer.
func (o *object) trackedBy(app *unstructured.Unstructured) bool {
	names := func(v string) bool {
		// Apps outside the namespace of Argo CD carry theirs in front.
		return v != "" && (v == app.GetName() || v == app.GetNamespace()+"_"+app.GetName())
	}
	if id := strings.SplitN(o.annotations[trackingID], ":", 3); len(id) == 3 {
		// <app>:<group>/<kind>:<namespace>/<name>. Operators copy annotations,
		// so the id has to be about this very object.
		group, kind, _ := strings.Cut(id[1], "/")
		ns, name, _ := strings.Cut(id[2], "/")
		return names(id[0]) && o.is(group, kind, ns, name)
	}
	return names(o.labels[instanceLabel])
}

func deploysHere(app *unstructured.Unstructured) bool {
	server := strings.TrimSuffix(nestedString(app, "spec", "destination", "server"), "/")
	name := nestedString(app, "spec", "destination", "name")
	return server == "https://kubernetes.default.svc" || name == "in-cluster" || server == "" && name == ""
}

// otherCluster reports whether a Flux object applies to a remote cluster.
func otherCluster(u *unstructured.Unstructured) bool {
	_, found, _ := unstructured.NestedMap(u.Object, "spec", "kubeConfig")
	return found
}

func fluxMatch(u *unstructured.Unstructured, objects []*object) match {
	m := match{by: "status.inventory"}
	entries, _, _ := unstructured.NestedSlice(u.Object, "status", "inventory", "entries")
	for _, o := range objects {
		for _, x := range entries {
			e, _ := x.(map[string]any)
			// <namespace>_<name>_<group>_<kind>
			if id := strings.Split(str(e, "id"), "_"); len(id) == 4 && o.is(id[2], id[3], id[0], id[1]) {
				m.objects = append(m.objects, o)
				break
			}
		}
	}
	if len(m.objects) > 0 || u.GetKind() != "HelmRelease" {
		return m
	}
	m.by = "helm release"
	ns, name := release(u)
	for _, o := range objects {
		if o.annotations["meta.helm.sh/release-name"] == name && o.annotations["meta.helm.sh/release-namespace"] == ns {
			m.objects = append(m.objects, o)
		}
	}
	return m
}

// release is where a HelmRelease installs and under which name. The history
// says what was done, the spec what is wanted.
func release(u *unstructured.Unstructured) (ns, name string) {
	if history, _, _ := unstructured.NestedSlice(u.Object, "status", "history"); len(history) > 0 {
		h, _ := history[0].(map[string]any)
		if ns, name = str(h, "namespace"), str(h, "name"); ns != "" && name != "" {
			return ns, name
		}
	}
	target := nestedString(u, "spec", "targetNamespace")
	if ns = target; ns == "" {
		ns = u.GetNamespace()
	}
	if name = nestedString(u, "spec", "releaseName"); name == "" {
		if name = u.GetName(); target != "" {
			name = target + "-" + name
		}
	}
	return ns, name
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

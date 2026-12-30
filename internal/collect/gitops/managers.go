package gitops

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/GlediLami/kubetective/internal/model"
)

// Workload is something broken that an update can manage.
type Workload struct {
	model.ResourceRef
	Labels, Annotations map[string]string
}

// managers finds what manages a workload without a look at every app. A scan can
// have a thousand broken workloads and hundreds of apps.
type managers struct {
	apps  *appIndex
	flux  map[string][]*unstructured.Unstructured // by what the inventory lists
	helms map[string][]*unstructured.Unstructured // by the release
}

func objectKey(kind, namespace, name string) string {
	return strings.ToLower(kind) + "/" + namespace + "/" + name
}

func indexManagers(apps []unstructured.Unstructured, flux []*unstructured.Unstructured) *managers {
	m := &managers{apps: indexApps(apps), flux: map[string][]*unstructured.Unstructured{}, helms: map[string][]*unstructured.Unstructured{}}
	for _, u := range flux {
		if otherCluster(u) {
			continue
		}
		for _, x := range sliceAt(u, "status", "inventory", "entries") {
			e, _ := x.(map[string]any)
			if id := strings.Split(str(e, "id"), "_"); len(id) == 4 {
				k := objectKey(id[3], id[0], id[1])
				m.flux[k] = append(m.flux[k], u)
			}
		}
		if u.GetKind() == "HelmRelease" {
			ns, name := release(u)
			m.helms[ns+"/"+name] = append(m.helms[ns+"/"+name], u)
		}
	}
	return m
}

// Managers are the updates that put a workload there, by the same rules as an
// investigation of the workload.
func (us *Updates) Managers(w Workload) map[model.ResourceRef]bool {
	if us.index == nil {
		us.index = indexManagers(us.apps, us.flux)
	}
	set := &objectSet{byKey: map[string]*object{}}
	o := set.add(w.Kind, w.Namespace, w.Name, false)
	o.labels, o.annotations = w.Labels, w.Annotations
	o.app = us.index.apps.tracking(o)
	key := objectKey(o.kind, o.namespace, o.name)
	out := map[model.ResourceRef]bool{}
	for _, app := range us.index.apps.candidates(o) {
		if len(argocdMatch(app, set.list).objects) > 0 {
			out[refOf(app)] = true
		}
	}
	flux := us.index.flux[key]
	if release := o.annotations["meta.helm.sh/release-name"]; release != "" {
		flux = append(flux[:len(flux):len(flux)], us.index.helms[o.annotations["meta.helm.sh/release-namespace"]+"/"+release]...)
	}
	for _, u := range flux {
		if len(fluxMatch(u, set.list).objects) > 0 {
			out[refOf(u)] = true
		}
	}
	return out
}

// appIndex finds the apps that a mark can name, and those that list an object.
type appIndex struct {
	byName, byObject map[string][]*unstructured.Unstructured
}

func indexApps(apps []unstructured.Unstructured) *appIndex {
	x := &appIndex{byName: map[string][]*unstructured.Unstructured{}, byObject: map[string][]*unstructured.Unstructured{}}
	for i := range apps {
		app := &apps[i]
		for _, name := range []string{app.GetName(), app.GetNamespace() + "_" + app.GetName()} {
			x.byName[name] = append(x.byName[name], app)
		}
		for _, r := range sliceAt(app, "status", "resources") {
			e, _ := r.(map[string]any)
			k := objectKey(str(e, "kind"), str(e, "namespace"), str(e, "name"))
			x.byObject[k] = append(x.byObject[k], app)
		}
	}
	return x
}

// candidates are the apps that can match an object whose mark was read.
func (x *appIndex) candidates(o *object) []*unstructured.Unstructured {
	if o.app == "" {
		return x.byObject[objectKey(o.kind, o.namespace, o.name)]
	}
	_, name, _ := strings.Cut(o.app, "/")
	return x.byName[name]
}

// sliceAt reads a list without a copy. Nobody may change it.
func sliceAt(u *unstructured.Unstructured, path ...string) []any {
	v, _, _ := unstructured.NestedFieldNoCopy(u.Object, path...)
	list, _ := v.([]any)
	return list
}

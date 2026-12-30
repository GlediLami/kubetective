package gitops

import (
	"context"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

type fields = map[string]any

func newObject(apiVersion, kind, ns, name string, f fields) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: fields{"apiVersion": apiVersion, "kind": kind}}
	for k, v := range f {
		u.Object[k] = v
	}
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

func deployment(name string, labels, annotations map[string]string) *unstructured.Unstructured {
	u := newObject("apps/v1", "Deployment", "prod", name, nil)
	u.SetLabels(labels)
	u.SetAnnotations(annotations)
	return u
}

// app lists resources given as group/kind/namespace/name.
func app(ns, name string, destination fields, resources ...string) *unstructured.Unstructured {
	var list []any
	for _, r := range resources {
		p := strings.Split(r, "/")
		list = append(list, fields{"group": p[0], "kind": p[1], "namespace": p[2], "name": p[3]})
	}
	return newObject("argoproj.io/v1alpha1", "Application", ns, name, fields{
		"spec":   fields{"destination": destination},
		"status": fields{"health": fields{"status": "Degraded"}, "resources": list},
	})
}

func flux(kind, ns, name string, spec, status fields) *unstructured.Unstructured {
	v := "kustomize.toolkit.fluxcd.io/v1"
	if kind == "HelmRelease" {
		v = "helm.toolkit.fluxcd.io/v2"
	}
	return newObject(v, kind, ns, name, fields{"spec": spec, "status": status})
}

func inventory(ids ...string) fields {
	var list []any
	for _, id := range ids {
		list = append(list, fields{"id": id, "v": "v1"})
	}
	return fields{"inventory": fields{"entries": list}}
}

func client(objs ...*unstructured.Unstructured) *fake.FakeDynamicClient {
	var list []runtime.Object
	for _, o := range objs {
		list = append(list, o)
	}
	return fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		fluxKustomizationGVR: "KustomizationList", fluxHelmReleaseGVR: "HelmReleaseList", argocdAppGVR: "ApplicationList",
	}, list...)
}

func owned(kind, name, ownerKind, ownerName string) model.Observation {
	return model.Observation{Kind: "resource.owner", Resource: model.ResourceRef{Kind: kind, Namespace: "prod", Name: name},
		Payload: fields{"owner_kind": ownerKind, "owner_name": ownerName}}
}

func podState(name, phase string) model.Observation {
	return model.Observation{Kind: "pod.state", Resource: model.ResourceRef{Kind: "pod", Namespace: "prod", Name: name}, Payload: fields{"phase": phase}}
}

func collected(t *testing.T, c *Collector, kind, name string, prior ...model.Observation) []model.Observation {
	t.Helper()
	target := model.ResourceRef{Kind: kind, Namespace: "prod", Name: name}
	obs, _, err := c.Collect(context.Background(), &collect.ScopePlan{Targets: []model.ResourceRef{target}, Prior: prior})
	if err != nil {
		t.Fatal(err)
	}
	return obs
}

func TestWhatManagesTheTarget(t *testing.T) {
	plain := deployment("a", nil, nil)
	here := fields{"server": "https://kubernetes.default.svc", "namespace": "prod"}
	away := fields{"server": "https://10.1.2.3", "namespace": "prod"}
	fluxLabels := func(group, ns, name string) map[string]string {
		return map[string]string{group + "/name": name, group + "/namespace": ns}
	}
	helm := map[string]string{"meta.helm.sh/release-name": "shop", "meta.helm.sh/release-namespace": "prod"}
	const kustomize, helmGroup = "kustomize.toolkit.fluxcd.io", "helm.toolkit.fluxcd.io"
	for name, c := range map[string]struct {
		objs []*unstructured.Unstructured
		want string // name:match of the object, or nothing
	}{
		"listed by the app":               {[]*unstructured.Unstructured{plain, app("argocd", "team-apps", here, "apps/Deployment/prod/a")}, "team-apps:status.resources"},
		"part of the name":                {[]*unstructured.Unstructured{plain, app("argocd", "alpha", here, "apps/Deployment/prod/alpha")}, ""},
		"same name, other namespace":      {[]*unstructured.Unstructured{plain, app("argocd", "a", here, "apps/Deployment/dev/a")}, ""},
		"same name, other kind":           {[]*unstructured.Unstructured{plain, app("argocd", "a", here, "/ConfigMap/prod/a")}, ""},
		"same name, other cluster":        {[]*unstructured.Unstructured{plain, app("argocd", "a", away, "apps/Deployment/prod/a")}, ""},
		"other address of this cluster":   {[]*unstructured.Unstructured{deployment("a", nil, map[string]string{trackingID: "x:apps/Deployment:prod/a"}), app("argocd", "x", away, "apps/Deployment/prod/a")}, "x:status.resources"},
		"tracking id":                     {[]*unstructured.Unstructured{deployment("a", nil, map[string]string{trackingID: "x:apps/Deployment:prod/a"}), app("argocd", "x", here)}, "x:tracking"},
		"tracking id, app in a namespace": {[]*unstructured.Unstructured{deployment("a", nil, map[string]string{trackingID: "team_x:apps/Deployment:prod/a"}), app("team", "x", here), app("other", "x", here)}, "x:tracking"},
		"copied tracking id":              {[]*unstructured.Unstructured{deployment("a", nil, map[string]string{trackingID: "x:apps/Deployment:prod/parent"}), app("argocd", "x", here)}, ""},
		"instance label":                  {[]*unstructured.Unstructured{deployment("a", map[string]string{instanceLabel: "x"}, nil), app("argocd", "x", here)}, "x:tracking"},
		"instance label, not in the list": {[]*unstructured.Unstructured{deployment("a", map[string]string{instanceLabel: "x"}, nil), app("argocd", "x", here, "apps/Deployment/prod/b")}, ""},
		"label of a Helm chart":           {[]*unstructured.Unstructured{deployment("a", map[string]string{"app.kubernetes.io/instance": "x"}, nil), app("argocd", "x", here)}, ""},

		"flux labels":              {[]*unstructured.Unstructured{deployment("a", fluxLabels(kustomize, "flux-system", "apps"), nil), flux("Kustomization", "flux-system", "apps", nil, nil), flux("Kustomization", "prod", "apps", nil, nil)}, "apps:labels"},
		"flux helm labels":         {[]*unstructured.Unstructured{deployment("a", fluxLabels(helmGroup, "releases", "shop"), nil), flux("HelmRelease", "releases", "shop", nil, nil)}, "shop:labels"},
		"flux inventory":           {[]*unstructured.Unstructured{plain, flux("Kustomization", "flux-system", "apps", nil, inventory("prod_a_apps_Deployment"))}, "apps:status.inventory"},
		"flux in the namespace":    {[]*unstructured.Unstructured{plain, flux("Kustomization", "prod", "a", nil, inventory("prod_alpha_apps_Deployment"))}, ""},
		"flux for another cluster": {[]*unstructured.Unstructured{plain, flux("Kustomization", "prod", "a", fields{"kubeConfig": fields{"secretRef": fields{"name": "x"}}}, inventory("prod_a_apps_Deployment"))}, ""},
		"helm release":             {[]*unstructured.Unstructured{deployment("a", nil, helm), flux("HelmRelease", "flux-system", "x", fields{"releaseName": "shop", "targetNamespace": "prod"}, nil)}, "x:helm release"},
		"helm release by history":  {[]*unstructured.Unstructured{deployment("a", nil, helm), flux("HelmRelease", "prod", "x", nil, fields{"history": []any{fields{"name": "shop", "namespace": "prod"}}})}, "x:helm release"},
		"other helm release":       {[]*unstructured.Unstructured{deployment("a", nil, helm), flux("HelmRelease", "prod", "shop-2", nil, nil)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, o := range collected(t, New(client(c.objs...)), "deployment", "a") {
				got = append(got, o.Resource.Name+":"+str(o.Payload, "match"))
				if w := analyze.PayloadStrings(o.Payload, "workloads"); len(w) != 1 || w[0] != "a" {
					t.Errorf("workloads = %v", w)
				}
			}
			if strings.Join(got, " ") != c.want {
				t.Errorf("got %v, want %q", got, c.want)
			}
		})
	}
}

// Two applications can have one name, in different namespaces. A plain name in a
// mark means the one next to Argo CD.
func TestApplicationsWithOneName(t *testing.T) {
	here, away := fields{"server": "https://kubernetes.default.svc"}, fields{"server": "https://remote.example:6443"}
	const deploymentA = "apps/Deployment/prod/a"
	home := func(u *unstructured.Unstructured) *unstructured.Unstructured {
		_ = unstructured.SetNestedField(u.Object, "argocd", "status", "controllerNamespace")
		return u
	}
	mark := func(name string) *unstructured.Unstructured {
		return deployment("a", nil, map[string]string{trackingID: name + ":apps/Deployment:prod/a"})
	}
	for name, c := range map[string]struct {
		mark string
		apps []*unstructured.Unstructured
		want string // namespaces of the applications
	}{
		"the one of Argo CD":         {"x", []*unstructured.Unstructured{home(app("argocd", "x", here, deploymentA)), home(app("team-b", "x", here, deploymentA))}, "argocd"},
		"the one of the team":        {"team-b_x", []*unstructured.Unstructured{home(app("argocd", "x", here, deploymentA)), home(app("team-b", "x", here, deploymentA))}, "team-b"},
		"another cluster":            {"x", []*unstructured.Unstructured{home(app("argocd", "x", here, deploymentA)), home(app("team-b", "x", away, deploymentA))}, "argocd"},
		"only the wrong one is left": {"x", []*unstructured.Unstructured{home(app("team-b", "x", away, deploymentA))}, ""},
		"old Argo CD, one is here":   {"x", []*unstructured.Unstructured{app("argocd", "x", here, deploymentA), app("team-b", "x", away, deploymentA)}, "argocd"},
		"old Argo CD, both are here": {"x", []*unstructured.Unstructured{app("argocd", "x", here, deploymentA), app("team-b", "x", here, deploymentA)}, ""},
		"old Argo CD, both are away": {"x", []*unstructured.Unstructured{app("argocd", "x", away, deploymentA), app("team-b", "x", away, deploymentA)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, o := range collected(t, New(client(append(c.apps, mark(c.mark))...)), "deployment", "a") {
				got = append(got, str(o.Payload, "app_namespace"))
			}
			if strings.Join(got, " ") != c.want {
				t.Errorf("got %v, want %q", got, c.want)
			}
		})
	}
}

func TestPodIsMatchedThroughItsOwners(t *testing.T) {
	chain := []model.Observation{podState("api-1-x", "Running"), owned("pod", "api-1-x", "ReplicaSet", "api-1"), owned("ReplicaSet", "api-1", "Deployment", "api")}
	obs := collected(t, New(client(app("argocd", "shop", nil, "apps/Deployment/prod/api"))), "pod", "api-1-x", chain...)
	if len(obs) != 1 || obs[0].Resource.Name != "shop" {
		t.Errorf("through the deployment: %+v", obs)
	}
	// An operator made the StatefulSet. Git only knows its custom resource.
	set := newObject("apps/v1", "StatefulSet", "prod", "db", nil)
	set.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "example.com/v1", Kind: "Database", Name: "main"}})
	obs = collected(t, New(client(set, app("argocd", "data", nil, "example.com/Database/prod/main"), app("argocd", "x", nil, "other.io/Database/prod/main"))),
		"pod", "db-0", podState("db-0", "Running"), owned("pod", "db-0", "StatefulSet", "db"))
	if len(obs) != 1 || obs[0].Resource.Name != "data" {
		t.Errorf("through the custom resource: %+v", obs)
	}
}

func TestServiceAndConfigMapAreContext(t *testing.T) {
	d := deployment("api", nil, nil)
	d.Object["spec"] = fields{"template": fields{"spec": fields{"containers": []any{fields{"name": "app",
		"envFrom": []any{fields{"configMapRef": fields{"name": "settings"}}}}}}}}
	svc := model.Observation{Kind: "service.state", Resource: model.ResourceRef{Kind: "service", Namespace: "prod", Name: "front"}}
	obs := collected(t, New(client(d, app("argocd", "config", nil, "/ConfigMap/prod/settings"), app("argocd", "net", nil, "/Service/prod/front"),
		app("argocd", "all", nil, "/Service/prod/front", "apps/Deployment/prod/api"))), "deployment", "api", svc)
	got := map[string]bool{}
	for _, o := range obs {
		got[o.Resource.Name] = o.Payload["context"] == true
	}
	if len(got) != 3 || !got["config"] || !got["net"] || got["all"] {
		t.Errorf("context = %v", got)
	}
}

func TestNamespaceTargetTakesOnlyBrokenWorkloads(t *testing.T) {
	prior := []model.Observation{podState("ok-0", "Running"), owned("pod", "ok-0", "StatefulSet", "ok"), podState("bad-0", "Pending"), owned("pod", "bad-0", "StatefulSet", "bad")}
	obs := collected(t, New(client(app("argocd", "fine", nil, "apps/StatefulSet/prod/ok"), app("argocd", "broken", nil, "apps/StatefulSet/prod/bad"))), "namespace", "prod", prior...)
	if len(obs) != 1 || obs[0].Resource.Name != "broken" {
		t.Errorf("got %+v", obs)
	}
}

// served answers discovery: the API resources by group version.
type served map[string]string

func (s served) ServerResourcesForGroupVersion(gv string) (*metav1.APIResourceList, error) {
	if s[gv] == "" {
		return nil, apierrors.NewNotFound(schema.GroupResource{}, gv)
	}
	return &metav1.APIResourceList{APIResources: []metav1.APIResource{{Name: s[gv]}}}, nil
}

func TestRefusedReads(t *testing.T) {
	refuse := func(err error) *fake.FakeDynamicClient {
		c := client(deployment("api", nil, nil))
		c.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if err != nil {
				return true, nil, err
			}
			return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("no"))
		})
		return c
	}
	unread := func(c *Collector) string {
		var out []string
		for _, o := range collected(t, c, "deployment", "api") {
			if o.Kind != "read.failed" || o.Payload["refused"] != true {
				t.Errorf("got %+v", o)
			}
			out = append(out, str(o.Payload, "resource"))
		}
		return strings.Join(out, ", ")
	}
	// The API server also refuses a kind that does not exist.
	if got := unread(New(refuse(nil)).WithDiscovery(served{})); got != "" {
		t.Errorf("no GitOps in the cluster, got %q", got)
	}
	if got := unread(New(refuse(nil)).WithDiscovery(served{"argoproj.io/v1alpha1": "rollouts"})); got != "" {
		t.Errorf("only Argo Rollouts, got %q", got)
	}
	if got := unread(New(refuse(nil)).WithDiscovery(served{"argoproj.io/v1alpha1": "applications"})); got != "applications.argoproj.io, deployments" {
		t.Errorf("got %q", got)
	}
	if got := unread(New(refuse(nil))); !strings.Contains(got, "helmreleases.helm.toolkit.fluxcd.io, kustomizations.kustomize.toolkit.fluxcd.io") {
		t.Errorf("got %q", got)
	}
	if got := unread(New(refuse(apierrors.NewNotFound(schema.GroupResource{}, "x")))); got != "" {
		t.Errorf("missing CRDs, got %q", got)
	}
	obs := collected(t, New(refuse(errors.New("timeout"))), "deployment", "api")
	kinds := map[string]bool{} // Flux is read in two namespaces
	for _, o := range obs {
		kinds[str(o.Payload, "resource")] = true
	}
	if len(kinds) != 4 || obs[0].Payload["refused"] != false || obs[0].Payload["reason"] != "no answer" {
		t.Errorf("got %+v", obs)
	}
}

func TestObjectWithoutStatus(t *testing.T) {
	if got := conditionSummary(newObject("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "prod", "x", nil)); got != "" {
		t.Errorf("got %q", got)
	}
}

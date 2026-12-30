package gitops

import (
	"context"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/GlediLami/kubetective/internal/collect"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
)

const (
	maxObjectReads = 20 // the rest is matched without its labels
	maxOwnerHops   = 4
)

// object is a part of the target that a GitOps tool can manage: the target, the
// owners of its pods, or a Service or ConfigMap next to them.
type object struct {
	group, kind, namespace, name string
	groupUnknown                 bool // an owner of a kind that is not in kinds
	beside                       bool // a Service or ConfigMap, which is only context
	labels, annotations          map[string]string
	app                          string // the Argo CD application in its tracking mark
}

func (o *object) is(group, kind, namespace, name string) bool {
	return o.name == name && o.namespace == namespace && strings.EqualFold(o.kind, kind) && (o.groupUnknown || o.group == group)
}

// kinds are the objects whose labels are read. deploy/rbac.yaml covers them.
var kinds = map[string]schema.GroupVersionResource{
	"pod":         {Version: "v1", Resource: "pods"},
	"service":     {Version: "v1", Resource: "services"},
	"replicaset":  {Group: "apps", Version: "v1", Resource: "replicasets"},
	"deployment":  {Group: "apps", Version: "v1", Resource: "deployments"},
	"statefulset": {Group: "apps", Version: "v1", Resource: "statefulsets"},
	"daemonset":   {Group: "apps", Version: "v1", Resource: "daemonsets"},
	"job":         {Group: "batch", Version: "v1", Resource: "jobs"},
	"cronjob":     {Group: "batch", Version: "v1", Resource: "cronjobs"},
	"ingress":     {Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"},
	"httproute":   {Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"},
	"gateway":     {Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"},
	"certificate": {Group: "cert-manager.io", Version: "v1", Resource: "certificates"},
}

// objectSet keeps one object per kind, namespace and name, in order.
type objectSet struct {
	byKey map[string]*object
	list  []*object
}

func (s *objectSet) add(kind, namespace, name string, beside bool) *object {
	kind = strings.ToLower(kind)
	key := kind + "/" + namespace + "/" + name
	if o := s.byKey[key]; o != nil {
		o.beside = o.beside && beside
		return o
	}
	gvr, known := kinds[kind]
	o := &object{group: gvr.Group, kind: kind, namespace: namespace, name: name, groupUnknown: !known, beside: beside}
	if kind == "configmap" {
		o.groupUnknown = false
	}
	s.byKey[key] = o
	s.list = append(s.list, o)
	return o
}

// objectsOf resolves the target. The Kubernetes collector ran before and left
// the pods and their owners in scope.Prior.
func (r *run) objectsOf(ctx context.Context, scope *collect.ScopePlan) []*object {
	set := &objectSet{byKey: map[string]*object{}}
	t := scope.Targets[0]
	kind := model.CanonicalKind(t.Kind)
	wide := kind == "" || kind == "namespace"
	if !wide {
		set.add(kind, t.Namespace, t.Name, false)
	}
	owners := map[string][2]string{}
	for _, o := range scope.Prior {
		if o.Kind == "resource.owner" {
			owners[strings.ToLower(o.Resource.String())] = [2]string{str(o.Payload, "owner_kind"), str(o.Payload, "owner_name")}
		}
	}
	broken := brokenPods(scope.Prior)
	for _, o := range scope.Prior {
		switch {
		case o.Kind == "pod.state":
			// In a whole namespace, the app of a healthy workload explains nothing.
			if wide && !broken[o.Resource.String()] {
				continue
			}
			ref := o.Resource
			for hop := 0; hop < maxOwnerHops; hop++ {
				set.add(ref.Kind, ref.Namespace, ref.Name, false)
				owner, ok := owners[strings.ToLower(ref.String())]
				if !ok {
					break
				}
				ref.Kind, ref.Name = owner[0], owner[1]
			}
		case o.Kind == "service.state" && !wide:
			set.add("service", o.Resource.Namespace, o.Resource.Name, true)
		}
	}
	// The list grows while the owners of its objects are added.
	reads := 0
	for i := 0; i < len(set.list) && reads < maxObjectReads; i++ {
		o := set.list[i]
		if _, owned := owners[o.kind+"/"+o.namespace+"/"+o.name]; owned || o.beside {
			continue
		}
		gvr, known := kinds[o.kind]
		if !known {
			continue
		}
		reads++
		r.read(ctx, gvr, o, set)
	}
	return set.list
}

// read fills in the labels and adds the owners and ConfigMaps of an object.
func (r *run) read(ctx context.Context, gvr schema.GroupVersionResource, o *object, set *objectSet) {
	u, err := r.dyn.Resource(gvr).Namespace(o.namespace).Get(ctx, o.name, metav1.GetOptions{})
	if err != nil {
		r.unread.NoteFor(err, gvr, o.namespace, "the labels that Flux and Argo CD set")
		return
	}
	o.labels, o.annotations = u.GetLabels(), u.GetAnnotations()
	for _, ref := range u.GetOwnerReferences() {
		owner := set.add(ref.Kind, o.namespace, ref.Name, false)
		if gv, err := schema.ParseGroupVersion(ref.APIVersion); err == nil && ref.APIVersion != "" {
			owner.group, owner.groupUnknown = gv.Group, false
		}
	}
	for _, name := range k8scollect.ConfigMapsOf(podSpec(u)) {
		set.add("configmap", o.namespace, name, true)
	}
}

// podSpec finds the pod spec of a pod or of a workload.
func podSpec(u *unstructured.Unstructured) corev1.PodSpec {
	var spec corev1.PodSpec
	for _, path := range [][]string{{"spec", "jobTemplate", "spec", "template", "spec"}, {"spec", "template", "spec"}, {"spec"}} {
		m, found, _ := unstructured.NestedMap(u.Object, path...)
		if !found {
			continue
		}
		if _, ok := m["containers"]; ok && runtime.DefaultUnstructuredConverter.FromUnstructured(m, &spec) == nil {
			return spec
		}
	}
	return corev1.PodSpec{}
}

func brokenPods(prior []model.Observation) map[string]bool {
	out := map[string]bool{}
	for _, o := range prior {
		switch o.Kind {
		case "container.waiting", "container.terminated":
			if o.Payload["reason"] != "Completed" {
				out[o.Resource.String()] = true
			}
		case "pod.state":
			if o.Payload["phase"] == "Pending" {
				out[o.Resource.String()] = true
			}
		}
	}
	return out
}

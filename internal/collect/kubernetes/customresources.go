package kubernetes

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// Custom resources that a broken pod waits for: a Database that is not ready, or
// an ExternalSecret that never made its Secret. Nothing in the pod names them as
// such, so a resource only counts when it is not ready and one of these holds:
// it names a Secret or ConfigMap that is missing, or the pod calls a host with
// its name.
//
// Reading them needs permission for each API group. Without it the report says
// what was not read, and the rest of the investigation is the same.

var (
	crdGVR        = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	apiServiceGVR = schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"}
)

const (
	maxCRDs         = 120
	maxCustomPerCRD = 200
	customParallel  = 8
	customTimeout   = 5 * time.Second
	// customGrace is how long an operator may take to look at a new object.
	customGrace = 60
)

// skipGroups hold objects that another collector reads, or one per pod or node.
var skipGroups = []string{"toolkit.fluxcd.io", "argoproj.io", "gateway.networking.k8s.io", "cilium.io", "projectcalico.org", "metrics.k8s.io", "wgpolicyk8s.io", "aquasecurity.github.io", "istio.io", "monitoring.coreos.com"}

// customObject is a custom resource that is not ready.
type customObject struct {
	kind, name, group     string
	plural, singular      string
	crdLabels             map[string]string
	state                 string // False | Unknown | none
	reason, message       string
	names                 map[string]bool // Secrets and ConfigMaps in its spec: true if it creates them
	created               time.Time
	conditionType, apiRef string
	fillsStatus           bool // another object of this kind has a status
}

// unreadyCustom lists the custom resources of a namespace that are not ready.
func (c *run) unreadyCustom(ctx context.Context, ns string) []customObject {
	if l, ok := c.unready[ns]; ok || c.dyn == nil {
		return l
	}
	c.unready[ns] = nil
	ctx, cancel := context.WithTimeout(ctx, customTimeout)
	defer cancel()
	crds, err := c.definitions(ctx)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			c.unreadCRDs[ns] = []string{crdGVR.Resource + "." + crdGVR.Group}
		}
		return nil
	}
	var mu sync.Mutex
	var out []customObject
	var wg sync.WaitGroup
	slots := make(chan struct{}, customParallel)
	asked := 0
	for i := range crds {
		crd := &crds[i]
		gvr, ok := namespacedVersion(crd)
		if !ok {
			continue
		}
		if asked++; asked > maxCRDs {
			mu.Lock()
			c.unreadCRDs[ns] = append(c.unreadCRDs[ns], gvr.Resource+"."+gvr.Group)
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			list, err := c.dyn.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{Limit: maxCustomPerCRD})
			if err != nil {
				if !apierrors.IsNotFound(err) { // no permission, or no time
					mu.Lock()
					c.unreadCRDs[ns] = append(c.unreadCRDs[ns], gvr.Resource+"."+gvr.Group)
					mu.Unlock()
				}
				return
			}
			// Some kinds never get a status. Then an empty one says nothing.
			fillsStatus := false
			for j := range list.Items {
				st, _, _ := unstructured.NestedMap(list.Items[j].Object, "status")
				fillsStatus = fillsStatus || len(st) > 0
			}
			for j := range list.Items {
				if o, ok := c.unreadyObject(crd, &list.Items[j]); ok {
					o.fillsStatus = fillsStatus
					mu.Lock()
					out = append(out, o)
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool {
		return out[i].group+out[i].kind+out[i].name < out[j].group+out[j].kind+out[j].name
	})
	sort.Strings(c.unreadCRDs[ns])
	c.unready[ns] = out
	return out
}

// definitions lists the CRDs. The answer can be megabytes, so all
// investigations of a scan share it for a minute.
func (c *run) definitions(ctx context.Context) ([]unstructured.Unstructured, error) {
	c.crds.mu.Lock()
	defer c.crds.mu.Unlock()
	if c.crds.list == nil || time.Since(c.crds.at) > time.Minute {
		l, err := c.dyn.Resource(crdGVR).List(ctx, metav1.ListOptions{Limit: 1000})
		if err != nil {
			return nil, err
		}
		c.crds.list, c.crds.at = l.Items, time.Now()
	}
	return c.crds.list, nil
}

// crdCache is shared by the runs of one collector.
type crdCache struct {
	mu   sync.Mutex
	list []unstructured.Unstructured
	at   time.Time
}

// namespacedVersion returns the stored version of a CRD whose objects have a
// status that an operator fills in.
func namespacedVersion(crd *unstructured.Unstructured) (schema.GroupVersionResource, bool) {
	group, _, _ := unstructured.NestedString(crd.Object, "spec", "group")
	plural, _, _ := unstructured.NestedString(crd.Object, "spec", "names", "plural")
	if scope, _, _ := unstructured.NestedString(crd.Object, "spec", "scope"); scope != "Namespaced" || group == "" || plural == "" {
		return schema.GroupVersionResource{}, false
	}
	for _, s := range skipGroups {
		if group == s || strings.HasSuffix(group, "."+s) {
			return schema.GroupVersionResource{}, false
		}
	}
	versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
	for _, v := range versions {
		m, _ := v.(map[string]any)
		name, _ := m["name"].(string)
		_, status, _ := unstructured.NestedMap(m, "subresources", "status")
		if m["served"] == true && status && name != "" {
			return schema.GroupVersionResource{Group: group, Version: name, Resource: plural}, true
		}
	}
	return schema.GroupVersionResource{}, false
}

// readyTypes are the condition types that say an object works, best first.
var readyTypes = []string{"Ready", "Available", "Healthy", "Synced", "Reconciled", "Provisioned"}

func (c *run) unreadyObject(crd, u *unstructured.Unstructured) (customObject, bool) {
	o := customObject{kind: u.GetKind(), name: u.GetName(), group: u.GroupVersionKind().Group, crdLabels: crd.GetLabels(), created: u.GetCreationTimestamp().Time}
	if u.GetDeletionTimestamp() != nil {
		return o, false
	}
	o.plural, _, _ = unstructured.NestedString(crd.Object, "spec", "names", "plural")
	o.singular, _, _ = unstructured.NestedString(crd.Object, "spec", "names", "singular")
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, want := range readyTypes {
		for _, x := range conds {
			m, _ := x.(map[string]any)
			if m["type"] != want {
				continue
			}
			if m["status"] == "True" {
				return o, false
			}
			o.conditionType = want
			o.state, _ = m["status"].(string)
			o.reason, _ = m["reason"].(string)
			o.message, _ = m["message"].(string)
		}
		if o.state != "" {
			break
		}
	}
	if o.state == "" {
		// Objects without any status were never looked at. One that has a status
		// of another shape says nothing.
		if status, _, _ := unstructured.NestedMap(u.Object, "status"); len(status) > 0 || secondsSince(o.created, c.now) < customGrace {
			return o, false
		}
		o.state = "none"
	}
	o.names = map[string]bool{}
	objectNames(u.Object["spec"], "", o.names)
	// The Secret of an ExternalSecret has its name, unless the spec says otherwise.
	if strings.Contains(o.kind, "Secret") || strings.Contains(o.kind, "ConfigMap") {
		o.names[o.name] = true
	}
	return o, true
}

var (
	// createsRE are fields that name what the resource itself creates.
	createsRE = regexp.MustCompile(`(?i)(^|\.)(target\.name|writeConnectionSecretToRef\.name|secretName)$`)
	// namesRE are fields that name a Secret or ConfigMap, to read or to create.
	namesRE = regexp.MustCompile(`(?i)(secret|credential|configmap)[^.]*(\.name)?$`)
	// lacksRE is a resource that waits for an object itself.
	lacksRE = regexp.MustCompile(`(?i)not ?found|does ?n.t exist|does not exist|missing|no such`)
)

// objectNames collects the Secrets and ConfigMaps that a spec names. A value in
// any other field, such as scaleTargetRef, has nothing to do with them.
func objectNames(v any, path string, out map[string]bool) {
	switch x := v.(type) {
	case string:
		if createsRE.MatchString(path) {
			out[x] = true
		} else if namesRE.MatchString(path) {
			out[x] = out[x] || false
		}
	case []any:
		for _, e := range x {
			objectNames(e, path, out)
		}
	case map[string]any:
		for k, e := range x {
			objectNames(e, strings.TrimPrefix(path+"."+k, "."), out)
		}
	}
}

// customObservations links a broken pod to custom resources that are not ready.
// deep also follows host names, which means listing custom resources for every
// broken pod. A scan does not do that.
func (c *run) customObservations(ctx context.Context, pod *corev1.Pod, res model.ResourceRef, deep bool) []model.Observation {
	if c.dyn == nil || PodProblem(pod) == "" || (PodProblem(pod) == "Pending" && pod.Spec.NodeName == "") {
		return nil
	}
	started := false
	for _, s := range pod.Status.ContainerStatuses {
		started = started || s.State.Running != nil || s.RestartCount > 0
	}
	if started && !deep || !started && len(podObjectRefs(pod)) == 0 {
		return nil
	}
	var out []model.Observation
	for _, o := range c.unreadyCustom(ctx, pod.Namespace) {
		link, via, creates := "", "", false
		if !started {
			for _, r := range podObjectRefs(pod) {
				made, named := o.names[r.name]
				if !named || !made && lacksRE.MatchString(o.reason+" "+o.message) {
					continue // it waits for the same object
				}
				link, via, creates = r.name, r.kind, made
				break
			}
		} else if len(o.name) > 2 && podCalls(pod, o.name) {
			// A service of that name that answers is all the pod needs.
			if svc := c.service(ctx, pod.Namespace, o.name); svc != nil {
				if ready, _, _ := c.endpointsCount(ctx, svc); ready > 0 {
					continue
				}
			}
			link, via = o.name, "host"
		}
		if link == "" {
			continue
		}
		p := map[string]any{"cr_kind": o.kind, "cr_name": o.name, "group": o.group, "link": link, "link_kind": via, "ready": o.state}
		if creates {
			p["creates"] = true
		}
		if o.state != "none" {
			p["condition"], p["reason"], p["message"] = o.conditionType, o.reason, o.message
		}
		// An operator that is down explains an object nobody looked at.
		if o.state == "none" {
			if name, problem := c.brokenOperator(ctx, o); name != "" {
				p["operator"], p["operator_problem"] = name, problem
			} else if !creates && !o.fillsStatus {
				continue // this kind may never get a status
			}
		}
		out = append(out, collect.NewObservation("customresource.state", model.SourceRef{System: "k8s", Query: "list " + o.plural + "." + o.group}, o.created, res, p, 1.0))
	}
	// Say so when the resource behind a missing object could be one of those that
	// this account may not read.
	if unread := c.unreadCRDs[pod.Namespace]; len(unread) > 0 && len(out) == 0 && !started && len(podObjectRefs(pod)) > 0 {
		out = append(out, collect.NewObservation("customresource.unread", model.SourceRef{System: "k8s", Query: "list custom resources"}, c.now, res,
			map[string]any{"resources": unread[:min(len(unread), 3)], "count": len(unread)}, 1.0))
	}
	return out
}

type objectRef struct{ kind, name string }

// podObjectRefs lists the Secrets and ConfigMaps a pod cannot start without.
// Only their names are used. No Secret is read.
func podObjectRefs(pod *corev1.Pod) []objectRef {
	var out []objectRef
	add := func(kind, name string, optional *bool) {
		if name != "" && (optional == nil || !*optional) {
			out = append(out, objectRef{kind, name})
		}
	}
	for _, list := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
		for i := range list {
			for _, e := range list[i].EnvFrom {
				if e.SecretRef != nil {
					add("Secret", e.SecretRef.Name, e.SecretRef.Optional)
				}
				if e.ConfigMapRef != nil {
					add("ConfigMap", e.ConfigMapRef.Name, e.ConfigMapRef.Optional)
				}
			}
			for _, e := range list[i].Env {
				if e.ValueFrom == nil {
					continue
				}
				if r := e.ValueFrom.SecretKeyRef; r != nil {
					add("Secret", r.Name, r.Optional)
				}
				if r := e.ValueFrom.ConfigMapKeyRef; r != nil {
					add("ConfigMap", r.Name, r.Optional)
				}
			}
		}
	}
	for i := range pod.Spec.Volumes {
		v := &pod.Spec.Volumes[i]
		if v.Secret != nil {
			add("Secret", v.Secret.SecretName, v.Secret.Optional)
		}
		if v.ConfigMap != nil {
			add("ConfigMap", v.ConfigMap.Name, v.ConfigMap.Optional)
		}
	}
	return out
}

// ConfigMapsOf lists the ConfigMaps a pod cannot start without.
func ConfigMapsOf(spec corev1.PodSpec) []string {
	var out []string
	for _, r := range podObjectRefs(&corev1.Pod{Spec: spec}) {
		if r.kind == "ConfigMap" {
			out = append(out, r.name)
		}
	}
	return out
}

// podCalls reports whether a pod uses name as a host.
func podCalls(pod *corev1.Pod, name string) bool {
	hit := false
	scan := func(text string, loose bool) { hit = hit || mentions(withoutLogin(text), name, pod.Namespace, loose) }
	for n, list := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
		for i := range list {
			ctr := &list[i]
			scan(strings.Join(append(append([]string{}, ctr.Command...), ctr.Args...), " "), n == 0)
			for _, e := range ctr.Env {
				scan(e.Value, addressKeyRE.MatchString(e.Name) && isBareHost(e.Value))
			}
			for _, p := range []*corev1.Probe{ctr.LivenessProbe, ctr.ReadinessProbe, ctr.StartupProbe} {
				if p != nil && p.Exec != nil {
					scan(strings.Join(p.Exec.Command, " "), true)
				}
			}
		}
	}
	return hit
}

// brokenOperator finds the Deployment that most likely looks after a custom
// resource, when none of its pods is available. Kubernetes does not record which
// one it is. The labels that Helm puts on both, or the name, have to do.
func (c *run) brokenOperator(ctx context.Context, o customObject) (name, problem string) {
	if !c.operatorsRead {
		c.operatorsRead = true
		if list, err := c.client.AppsV1().Deployments("").List(ctx, metav1.ListOptions{Limit: podListCap}); err == nil {
			for i := range list.Items {
				if d := &list.Items[i]; d.Status.AvailableReplicas == 0 {
					c.downDeployments = append(c.downDeployments, d)
				}
			}
		} else {
			c.unreadFor(err, "deployments", "", "whether the operator of a custom resource runs", "")
		}
	}
	for _, d := range c.downDeployments {
		if !operates(d, o) {
			continue
		}
		if d.Spec.Replicas != nil && *d.Spec.Replicas == 0 {
			if m := c.onPurpose(ctx, "deployment", d.Namespace, d.Name, d.Annotations); m != nil {
				return d.Namespace + "/" + d.Name, "scaled to 0 on purpose by " + m.tool
			}
			return d.Namespace + "/" + d.Name, "scaled to 0"
		}
		problem = "no pod is available"
		pods, err := c.listPods(ctx, d.Namespace)
		c.unreadFor(err, "pods", d.Namespace, "why the operator of a custom resource is down", "")
		for i := range pods {
			if labelsMatch(d.Spec.Template.Labels, pods[i].Labels) {
				if r := PodProblem(&pods[i]); r != "" {
					if problem = r; r == "Error" {
						problem = "its pod crashes"
					}
				}
			}
		}
		return d.Namespace + "/" + d.Name, problem
	}
	return "", ""
}

func operates(d *appsv1.Deployment, o customObject) bool {
	for _, k := range []string{"app.kubernetes.io/instance", "app.kubernetes.io/part-of"} {
		if v := o.crdLabels[k]; v != "" && d.Labels[k] == v {
			return true
		}
	}
	name := strings.ToLower(d.Name)
	// cert-manager.io is looked after by cert-manager.
	if first, _, _ := strings.Cut(o.group, "."); strings.Contains(first, "-") && strings.HasPrefix(name, first) {
		return true
	}
	if !strings.Contains(name, "operator") && !strings.Contains(name, "controller") && !strings.Contains(name, "manager") {
		return false
	}
	for _, w := range []string{o.singular, o.plural, strings.ToLower(o.kind)} {
		if len(w) > 3 && strings.Contains(name, w) {
			return true
		}
	}
	return false
}

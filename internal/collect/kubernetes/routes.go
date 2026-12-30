package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// What leads traffic from outside to a Service: Ingress, HTTPRoute, Gateway,
// and the cert-manager Certificates behind them.
//
// The TLS Secret itself is never read, so the expiry of a certificate is only
// known when cert-manager manages it.

var (
	gatewayGVR     = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}
	httpRouteGVR   = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}
	certificateGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
)

const (
	classAnnotation        = "kubernetes.io/ingress.class"
	defaultClassAnnotation = "ingressclass.kubernetes.io/is-default-class"
	// maxRouteBackends bounds how many services behind one route are investigated.
	maxRouteBackends = 5
)

// WithDynamic adds a client for resources that are not built in: the Gateway API,
// cert-manager, Kueue and KEDA. Without one, or without their CRDs, they are skipped.
func (c *Collector) WithDynamic(dyn dynamic.Interface) *Collector {
	c.dyn = dyn
	return c
}

// Dynamic returns the client given to WithDynamic, or nil.
func (c *Collector) Dynamic() dynamic.Interface { return c.dyn }

// custom lists objects of an extension API, once per collection. A cluster
// without the API has none, which is not an error.
func (c *run) custom(ctx context.Context, gvr schema.GroupVersionResource, ns string) ([]unstructured.Unstructured, error) {
	return c.customFor(ctx, gvr, ns, lost(nameOf(gvr)))
}

// customFor is custom with its own text for what a failure hides.
func (c *run) customFor(ctx context.Context, gvr schema.GroupVersionResource, ns, lost string) ([]unstructured.Unstructured, error) {
	if c.dyn == nil {
		return nil, nil
	}
	k := gvr.Resource + "/" + ns
	if l, ok := c.extra[k]; ok {
		return l.items, l.err
	}
	var l customList
	list, err := c.dyn.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{})
	switch {
	case err == nil:
		l.items = list.Items
	case apierrors.IsNotFound(err), refused(err) && !c.served(gvr):
	default:
		l.err = err
		c.unreadFor(err, nameOf(gvr), ns, lost, "")
	}
	c.extra[k] = l
	return l.items, l.err
}

type customList struct {
	items []unstructured.Unstructured
	err   error
}

func (c *run) ingressesIn(ctx context.Context, ns string) ([]netv1.Ingress, error) {
	if l, ok := c.ingresses[ns]; ok {
		return l, nil
	}
	list, err := c.client.NetworkingV1().Ingresses(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		c.unread(err, "ingresses", ns)
		return nil, err
	}
	c.ingresses[ns] = list.Items
	return list.Items, nil
}

// backend is one service a route points at.
type backend struct{ namespace, service, port string }

// backendFacts says for each backend whether it exists. only keeps the ones that
// point at one service, for an investigation that is not about the route.
func (c *run) backendFacts(ctx context.Context, home string, list []backend, only string) []map[string]any {
	out := []map[string]any{}
	seen := map[backend]bool{}
	for _, b := range list {
		if seen[b] || (only != "" && b.namespace+"/"+b.service != only) {
			continue
		}
		seen[b] = true
		if _, err := c.servicesInNamespace(ctx, b.namespace); err != nil {
			continue // not allowed to look, so nothing is known
		}
		f := map[string]any{"service": b.service, "port": b.port, "exists": false}
		if home != b.namespace { // an HTTPRoute can cross namespaces
			f["namespace"] = b.namespace
		}
		if svc := c.service(ctx, b.namespace, b.service); svc != nil {
			f["exists"], f["port_exists"] = true, svc.Spec.Type == corev1.ServiceTypeExternalName || b.port == "" || hasPort(svc, b.port)
		}
		out = append(out, f)
	}
	return out
}

func hasPort(svc *corev1.Service, port string) bool {
	for _, p := range svc.Spec.Ports {
		if p.Name == port || strconv.Itoa(int(p.Port)) == port {
			return true
		}
	}
	return false
}

func ingressBackends(ing *netv1.Ingress) []backend {
	var out []backend
	add := func(b *netv1.IngressBackend) {
		if b == nil || b.Service == nil {
			return
		}
		port := b.Service.Port.Name
		if port == "" && b.Service.Port.Number != 0 {
			port = strconv.Itoa(int(b.Service.Port.Number))
		}
		out = append(out, backend{ing.Namespace, b.Service.Name, port})
	}
	add(ing.Spec.DefaultBackend)
	for _, r := range ing.Spec.Rules {
		if r.HTTP == nil {
			continue
		}
		for i := range r.HTTP.Paths {
			add(&r.HTTP.Paths[i].Backend)
		}
	}
	return out
}

func (c *run) ingressState(ctx context.Context, ing *netv1.Ingress, only string) model.Observation {
	payload := map[string]any{
		"backends":    c.backendFacts(ctx, ing.Namespace, ingressBackends(ing), only),
		"has_address": len(ing.Status.LoadBalancer.Ingress) > 0,
		"age_seconds": secondsSince(ing.CreationTimestamp.Time, c.now),
	}
	class := deref(ing.Spec.IngressClassName)
	if class != "" {
		payload["class"] = class
	} else if a := ing.Annotations[classAnnotation]; a != "" {
		payload["class"], payload["class_exists"] = a, true // the old way needs no IngressClass
	}
	if _, known := payload["class_exists"]; !known {
		if list, err := c.client.NetworkingV1().IngressClasses().List(ctx, metav1.ListOptions{}); err == nil {
			exists := false
			for _, ic := range list.Items {
				if ic.Name == class || (class == "" && ic.Annotations[defaultClassAnnotation] == "true") {
					exists = true
				}
			}
			payload["class_exists"] = exists
		} else if len(ing.Status.LoadBalancer.Ingress) == 0 { // with an address, somebody handles it
			c.unread(err, "ingressclasses", "")
		}
	}
	return collect.NewObservation("route.state", model.SourceRef{System: "k8s", Query: fmt.Sprintf("GET /apis/networking.k8s.io/v1/namespaces/%s/ingresses/%s", ing.Namespace, ing.Name)},
		ing.CreationTimestamp.Time, ingressRef(ing), payload, 1.0)
}

func ingressRef(ing *netv1.Ingress) model.ResourceRef {
	return model.ResourceRef{Kind: "ingress", Namespace: ing.Namespace, Name: ing.Name}
}

func ingressSecrets(ing *netv1.Ingress) map[string]bool {
	out := map[string]bool{}
	for _, t := range ing.Spec.TLS {
		out[t.SecretName] = true
	}
	return out
}

// certificates reports the cert-manager Certificates that fill the given Secrets.
func (c *run) certificates(ctx context.Context, via model.ResourceRef, secrets map[string]bool) []model.Observation {
	ns := via.Namespace
	if len(secrets) == 0 {
		return nil
	}
	list, _ := c.custom(ctx, certificateGVR, ns)
	var out []model.Observation
	for i := range list {
		u := &list[i]
		if !secrets[nested(u.Object, "spec", "secretName")] {
			continue
		}
		p := map[string]any{"via": via.Kind + "/" + via.Name, "age_seconds": secondsSince(u.GetCreationTimestamp().Time, c.now), "ready": false}
		for _, cond := range conditions(u.Object, "status", "conditions") {
			if cond["type"] == "Ready" {
				p["ready"], p["reason"], p["message"] = cond["status"] == "True", cond["reason"], cond["message"]
			}
		}
		ts := u.GetCreationTimestamp().Time
		if s := nested(u.Object, "status", "notAfter"); s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				p["not_after"], p["seconds_left"] = s, int64(t.Sub(c.now).Seconds())
				if t.Before(c.now) {
					ts = t
				}
			}
		}
		out = append(out, collect.NewObservation("certificate.state", model.SourceRef{System: "k8s", Query: "GET /apis/cert-manager.io/v1/namespaces/" + ns + "/certificates/" + u.GetName()},
			ts, model.ResourceRef{Kind: "certificate", Namespace: ns, Name: u.GetName()}, p, 1.0))
	}
	return out
}

func routeBackends(u *unstructured.Unstructured) []backend {
	var out []backend
	for _, rule := range objects(u.Object, "spec", "rules") {
		for _, r := range objects(rule, "backendRefs") {
			if k := nested(r, "kind"); k != "" && k != "Service" {
				continue
			}
			ns := nested(r, "namespace")
			if ns == "" {
				ns = u.GetNamespace()
			}
			port := ""
			if n, ok := r["port"].(int64); ok {
				port = strconv.FormatInt(n, 10)
			}
			out = append(out, backend{ns, nested(r, "name"), port})
		}
	}
	return out
}

// httpRouteState reports an HTTPRoute and the Gateways it attaches to.
func (c *run) httpRouteState(ctx context.Context, u *unstructured.Unstructured, only string) []model.Observation {
	var gateways []model.Observation
	missing := []string{}
	for _, p := range objects(u.Object, "spec", "parentRefs") {
		if k := nested(p, "kind"); k != "" && k != "Gateway" {
			continue
		}
		ns, name := nested(p, "namespace"), nested(p, "name")
		if ns == "" {
			ns = u.GetNamespace()
		}
		list, err := c.custom(ctx, gatewayGVR, ns)
		if err != nil {
			continue
		}
		found := false
		for i := range list {
			if list[i].GetName() == name {
				found = true
				gateways = append(gateways, c.gatewayState(ctx, &list[i])...)
			}
		}
		if !found {
			missing = append(missing, name)
		}
	}
	var bad []map[string]any
	parents := objects(u.Object, "status", "parents")
	for _, p := range parents {
		bad = append(bad, unhappy(conditions(p, "conditions"))...)
	}
	o := collect.NewObservation("route.state", model.SourceRef{System: "k8s", Query: fmt.Sprintf("GET /apis/gateway.networking.k8s.io/v1/namespaces/%s/httproutes/%s", u.GetNamespace(), u.GetName())},
		u.GetCreationTimestamp().Time, model.ResourceRef{Kind: "httproute", Namespace: u.GetNamespace(), Name: u.GetName()}, map[string]any{
			"backends":         c.backendFacts(ctx, u.GetNamespace(), routeBackends(u), only),
			"conditions":       bad,
			"seen":             len(parents) > 0, // a controller has looked at it
			"missing_gateways": missing,
			"age_seconds":      secondsSince(u.GetCreationTimestamp().Time, c.now),
		}, 1.0)
	return append([]model.Observation{o}, gateways...)
}

func (c *run) gatewayState(ctx context.Context, u *unstructured.Unstructured) []model.Observation {
	bad := unhappy(conditions(u.Object, "status", "conditions"))
	for _, l := range objects(u.Object, "status", "listeners") {
		for _, cond := range unhappy(conditions(l, "conditions")) {
			cond["listener"] = nested(l, "name")
			bad = append(bad, cond)
		}
	}
	secrets := map[string]bool{}
	for _, l := range objects(u.Object, "spec", "listeners") {
		for _, r := range objects(l, "tls", "certificateRefs") {
			if ns := nested(r, "namespace"); ns == "" || ns == u.GetNamespace() {
				secrets[nested(r, "name")] = true
			}
		}
	}
	o := collect.NewObservation("gateway.state", model.SourceRef{System: "k8s", Query: fmt.Sprintf("GET /apis/gateway.networking.k8s.io/v1/namespaces/%s/gateways/%s", u.GetNamespace(), u.GetName())},
		u.GetCreationTimestamp().Time, model.ResourceRef{Kind: "gateway", Namespace: u.GetNamespace(), Name: u.GetName()}, map[string]any{
			"class": nested(u.Object, "spec", "gatewayClassName"), "conditions": bad,
			"age_seconds": secondsSince(u.GetCreationTimestamp().Time, c.now),
		}, 1.0)
	return append([]model.Observation{o}, c.certificates(ctx, o.Resource, secrets)...)
}

// unhappy keeps the conditions that say something is wrong. All conditions of
// the Gateway API are good when true, except Conflicted and OverlappingTLSConfig.
func unhappy(conds []map[string]any) []map[string]any {
	out := []map[string]any{}
	for _, c := range conds {
		inverted := c["type"] == "Conflicted" || c["type"] == "OverlappingTLSConfig" || c["type"] == "PartiallyInvalid"
		if (c["status"] == "True") == inverted && c["status"] != "" {
			out = append(out, c)
		}
	}
	return out
}

// inFront reports the routes that lead to a service.
func (c *run) inFront(ctx context.Context, svc *corev1.Service) []model.Observation {
	id := svc.Namespace + "/" + svc.Name
	if c.fronted[id] {
		return nil
	}
	c.fronted[id] = true
	var obs []model.Observation
	leadsHere := func(bs []backend) bool {
		for _, b := range bs {
			if b.namespace+"/"+b.service == id {
				return true
			}
		}
		return false
	}
	if list, err := c.ingressesIn(ctx, svc.Namespace); err == nil {
		for i := range list {
			if leadsHere(ingressBackends(&list[i])) {
				obs = append(obs, c.ingressState(ctx, &list[i], id))
				obs = append(obs, c.certificates(ctx, ingressRef(&list[i]), ingressSecrets(&list[i]))...)
			}
		}
	}
	if list, err := c.custom(ctx, httpRouteGVR, svc.Namespace); err == nil {
		for i := range list {
			if leadsHere(routeBackends(&list[i])) {
				obs = append(obs, c.httpRouteState(ctx, &list[i], id)...)
			}
		}
	}
	return obs
}

// allRoutes reports every route and gateway of a namespace, or of the cluster.
func (c *run) allRoutes(ctx context.Context, ns string) (obs []model.Observation, unchecked []string) {
	if list, err := c.ingressesIn(ctx, ns); err == nil {
		for i := range list {
			obs = append(obs, c.ingressState(ctx, &list[i], ""))
			obs = append(obs, c.certificates(ctx, ingressRef(&list[i]), ingressSecrets(&list[i]))...)
		}
	} else {
		unchecked = append(unchecked, "ingresses")
	}
	if list, err := c.custom(ctx, httpRouteGVR, ns); err == nil {
		for i := range list {
			obs = append(obs, c.httpRouteState(ctx, &list[i], "")...)
		}
	} else {
		unchecked = append(unchecked, "httproutes")
	}
	if list, err := c.custom(ctx, gatewayGVR, ns); err == nil {
		for i := range list {
			obs = append(obs, c.gatewayState(ctx, &list[i])...)
		}
	} else {
		unchecked = append(unchecked, "gateways")
	}
	return dedupObservations(obs), unchecked
}

// Routes reads every route and gateway of a namespace, or of the cluster when ns
// is empty. The scan uses it.
func Routes(ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface, ns string, now time.Time) ([]model.Observation, []string) {
	return New(client).WithDynamic(dyn).newRun(now).allRoutes(ctx, ns)
}

// collectRoute investigates an ingress, HTTPRoute or gateway, and the services
// behind it.
func (c *run) collectRoute(ctx context.Context, scope *collect.ScopePlan, kind, ns, name string) ([]model.Observation, []model.SourceRef, error) {
	var obs []model.Observation
	var backends []backend
	eventKind := map[string]string{"ingress": "Ingress", "httproute": "HTTPRoute", "gateway": "Gateway"}[kind]
	if kind == "ingress" {
		ing, err := c.client.NetworkingV1().Ingresses(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			c.unread(err, "ingresses", ns)
			return nil, nil, fmt.Errorf("get ingress %s/%s: %w", ns, name, err)
		}
		c.noteOwner("ingress", ns, name, ing.ObjectMeta)
		obs = append([]model.Observation{c.ingressState(ctx, ing, "")}, c.certificates(ctx, ingressRef(ing), ingressSecrets(ing))...)
		backends = ingressBackends(ing)
	} else {
		if c.dyn == nil {
			return nil, nil, errors.New("this connection cannot read the Gateway API")
		}
		gvr := httpRouteGVR
		if kind == "gateway" {
			gvr = gatewayGVR
		}
		u, err := c.dyn.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			c.unread(err, gvr.Resource, ns)
			return nil, nil, fmt.Errorf("get %s %s/%s: %w", kind, ns, name, err)
		}
		if kind == "gateway" {
			obs = c.gatewayState(ctx, u)
		} else {
			obs, backends = c.httpRouteState(ctx, u, ""), routeBackends(u)
		}
	}
	refs := []model.SourceRef{obs[0].Source}
	if evs, err := c.eventsFor(ctx, ns, eventKind, name, scope.Window); err == nil {
		obs = append(obs, evs...)
	}
	done := map[string]bool{}
	for _, b := range backends {
		if done[b.namespace+"/"+b.service] || len(done) >= maxRouteBackends || c.service(ctx, b.namespace, b.service) == nil {
			continue
		}
		done[b.namespace+"/"+b.service] = true
		// The route is known already. Looking at it from the service would add a
		// second, partial view of it.
		c.fronted[b.namespace+"/"+b.service] = true
		if o, r, err := c.collectService(ctx, scope, b.namespace, b.service); err == nil {
			obs, refs = append(obs, o...), append(refs, r...)
		}
	}
	return obs, refs, nil
}

func nested(o map[string]any, path ...string) string {
	s, _, _ := unstructured.NestedString(o, path...)
	return s
}

func objects(o map[string]any, path ...string) []map[string]any {
	l, _, _ := unstructured.NestedFieldNoCopy(o, path...)
	items, _ := l.([]any)
	var out []map[string]any
	for _, x := range items {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// conditions reads a list of conditions without their timestamps.
func conditions(o map[string]any, path ...string) []map[string]any {
	var out []map[string]any
	for _, c := range objects(o, path...) {
		out = append(out, map[string]any{"type": nested(c, "type"), "status": nested(c, "status"), "reason": nested(c, "reason"), "message": strings.TrimSpace(nested(c, "message"))})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i]["type"].(string) < out[j]["type"].(string) })
	return out
}

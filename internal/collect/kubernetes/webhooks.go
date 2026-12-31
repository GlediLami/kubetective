package kubernetes

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// Admission webhooks that cannot answer. With failurePolicy Fail the API server
// then refuses everything that the webhook matches.
//
// Only the rules, the Service and its endpoints are looked at. The caBundle is a
// public certificate. Its expiry is read, and nothing else of it is kept.

const (
	webhookGroup = "admissionregistration.k8s.io"
	lostWebhooks = "webhooks that can block every new pod"
	// Webhooks is what a scan calls the two kinds that it could not read.
	Webhooks = "admission webhooks"
	// injectAnnotation names the Certificate that cert-manager copies the CA from.
	injectAnnotation = "cert-manager.io/inject-ca-from"
)

// hook is one webhook of either kind of configuration.
type hook struct {
	kind, config, inject string
	created              time.Time
	name                 string
	fail                 bool
	timeout              int64
	client               admissionv1.WebhookClientConfig
	rules                []admissionv1.RuleWithOperations
	namespaces, objects  *metav1.LabelSelector
	conditions           []admissionv1.MatchCondition
}

func (c *run) listHooks(ctx context.Context) ([]hook, error) {
	api := c.client.AdmissionregistrationV1()
	var out []hook
	add := func(kind string, m metav1.ObjectMeta, name string, policy *admissionv1.FailurePolicyType, timeout *int32, h hook) {
		h.kind, h.config, h.inject, h.created, h.name = kind, m.Name, m.Annotations[injectAnnotation], m.CreationTimestamp.Time, name
		h.fail, h.timeout = policy == nil || *policy == admissionv1.Fail, 10
		if timeout != nil {
			h.timeout = int64(*timeout)
		}
		out = append(out, h)
	}
	validating, err := collect.List(ctx, "validatingwebhookconfigurations", func() (*admissionv1.ValidatingWebhookConfigurationList, error) {
		return api.ValidatingWebhookConfigurations().List(ctx, metav1.ListOptions{})
	})
	if err == nil {
		for _, cfg := range validating.Items {
			for _, w := range cfg.Webhooks {
				add("validatingwebhookconfiguration", cfg.ObjectMeta, w.Name, w.FailurePolicy, w.TimeoutSeconds,
					hook{client: w.ClientConfig, rules: w.Rules, namespaces: w.NamespaceSelector, objects: w.ObjectSelector, conditions: w.MatchConditions})
			}
		}
	}
	mutating, merr := collect.List(ctx, "mutatingwebhookconfigurations", func() (*admissionv1.MutatingWebhookConfigurationList, error) {
		return api.MutatingWebhookConfigurations().List(ctx, metav1.ListOptions{})
	})
	if merr == nil {
		for _, cfg := range mutating.Items {
			for _, w := range cfg.Webhooks {
				add("mutatingwebhookconfiguration", cfg.ObjectMeta, w.Name, w.FailurePolicy, w.TimeoutSeconds,
					hook{client: w.ClientConfig, rules: w.Rules, namespaces: w.NamespaceSelector, objects: w.ObjectSelector, conditions: w.MatchConditions})
			}
		}
	} else if err == nil {
		err = merr
	}
	return out, err
}

// hookBackend says what is wrong with the Service of a webhook. unknown is set when
// it could not be read, starting when its pods are only just coming up.
type hookBackend struct {
	problem           string // missing | endpoints | ""
	unknown, starting bool
	pod, reason       string
	pods              []*corev1.Pod
	refs              []any // see backendRefs
}

func (c *run) backendOf(ctx context.Context, ns, name string) hookBackend {
	if _, err := c.servicesInNamespace(ctx, ns); err != nil {
		return hookBackend{unknown: true}
	}
	svc := c.service(ctx, ns, name)
	if svc == nil {
		return hookBackend{problem: "missing"}
	}
	b := hookBackend{pods: c.podsSelectedBy(ctx, svc)}
	b.refs = backendRefs(svc, b.pods)
	ready, _, known := c.endpointsCount(ctx, svc)
	if !known || svc.Spec.Type == corev1.ServiceTypeExternalName {
		b.unknown = true
		return b
	}
	if ready > 0 {
		return b
	}
	b.problem = "endpoints"
	for _, p := range b.pods {
		reason := PodProblem(p)
		if (reason == "" || reason == "NotReady" || reason == "Pending") && c.now.Sub(p.CreationTimestamp.Time) < analyze.StartupGrace*time.Second {
			b.starting = true
		}
		if reason != "" && b.pod == "" {
			b.pod, b.reason = p.Name, reason
		}
	}
	return b
}

// webhookStates reports webhooks as facts. Without want it reports those with a
// problem, and with want those that it accepts by name. ns limits it to webhooks
// that match something in that namespace.
func (c *run) webhookStates(ctx context.Context, ns string, want func(string) bool) ([]model.Observation, error) {
	hooks, err := c.listHooks(ctx)
	backends := map[string]hookBackend{}
	var known map[string]map[string]string // labels by namespace, nil when unknown
	asked := false
	var out []model.Observation
	for _, h := range hooks {
		if want != nil && !want(h.name) || h.client.Service == nil && want == nil {
			continue // what a URL points to cannot be checked
		}
		p := map[string]any{"webhook": h.name, "fail": h.fail, "timeout_seconds": h.timeout}
		problem, starting := "", false
		if s := h.client.Service; s != nil {
			key := s.Namespace + "/" + s.Name
			b, ok := backends[key]
			if !ok {
				b = c.backendOf(ctx, s.Namespace, s.Name)
				backends[key] = b
			}
			problem, starting = b.problem, b.starting
			p["service"], p["service_namespace"] = s.Name, s.Namespace
			if problem == "endpoints" && len(b.refs) > 0 {
				p["backed_by"] = b.refs
			}
			if b.unknown {
				p["backend_unknown"] = true
			}
			if b.pod != "" {
				p["failing_pod"], p["failing_reason"] = b.pod, b.reason
			} else if problem == "endpoints" {
				p["pods"] = int64(len(b.pods))
				if ref := c.scaledDownBehind(ctx, s.Namespace, s.Name); ref != "" {
					p["scaled_down"] = ref
				}
			}
		} else {
			p["url"] = true
		}
		if problem == "" {
			if until, ok := caExpiry(h.client.CABundle); ok && until.Before(c.now) {
				problem, p["ca_not_after"] = "ca-expired", until.UTC().Format(time.RFC3339)
			} else if name, until, ok := c.injected(ctx, h.inject); ok && until.Before(c.now) {
				problem, p["certificate"], p["ca_not_after"] = "certificate-expired", name, until.UTC().Format(time.RFC3339)
			}
		}
		if want == nil && (problem == "" || starting || c.now.Sub(h.created) < analyze.StartupGrace*time.Second) {
			continue
		}
		if !asked {
			known, asked = c.labelsOfNamespaces(ctx, ns), true
		}
		if problem != "" {
			p["problem"] = problem
		}
		hit := c.matchFacts(h, known, backends, p)
		if ns != "" && want == nil && !hit {
			continue
		}
		out = append(out, collect.NewObservation("webhook.state", model.SourceRef{System: "k8s", Query: "list " + h.kind + "s." + webhookGroup}, c.now,
			model.ResourceRef{Kind: h.kind, Name: h.config}, p, 1.0))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Resource.Name < out[j].Resource.Name })
	return out, err
}

// matchFacts adds what a webhook matches. hit is false when its namespaceSelector
// matches none of the namespaces that were looked at.
func (c *run) matchFacts(h hook, known map[string]map[string]string, backends map[string]hookBackend, p map[string]any) (hit bool) {
	rules := []any{}
	for _, r := range h.rules {
		var ops, what []any
		for _, o := range r.Operations {
			ops = append(ops, string(o))
		}
		for _, g := range r.APIGroups {
			for _, res := range r.Resources {
				if g != "" {
					res += "." + g
				}
				what = append(what, res)
			}
		}
		rules = append(rules, map[string]any{"operations": ops, "matches": what})
	}
	p["rules"] = rules
	stops := []any{}
	for _, w := range podSources {
		if matchesRule(h.rules, admissionv1.Create, w.group, w.resource) {
			stops = append(stops, w.resource)
		}
	}
	// The kubelet renews a lease as its sign of life.
	beats := matchesRule(h.rules, admissionv1.Update, "coordination.k8s.io", "leases")
	p["stops"] = stops
	if len(h.conditions) > 0 {
		var names []any
		for _, m := range h.conditions {
			names = append(names, m.Name)
		}
		p["match_conditions"] = names
	}
	if s := hookSelector(h.namespaces); s != "" {
		p["namespace_selector"] = s
	}
	if s := hookSelector(h.objects); s != "" {
		p["object_selector"] = s
	}
	sel, err := metav1.LabelSelectorAsSelector(h.namespaces)
	if h.namespaces == nil {
		sel, err = labels.Everything(), nil
	}
	if err != nil {
		return true
	}
	if known == nil {
		p["node_leases"] = beats && sel.Empty()
		return true
	}
	n := 0
	for _, l := range known {
		if sel.Matches(labels.Set(l)) {
			n++
		}
	}
	p["namespaces_hit"], p["namespaces_seen"] = int64(n), int64(len(known))
	p["node_leases"] = beats && known["kube-node-lease"] != nil && sel.Matches(labels.Set(known["kube-node-lease"]))
	if s := h.client.Service; s != nil && known[s.Namespace] != nil && p["problem"] != "missing" && slices.Contains(stops, any("pods")) && len(h.conditions) == 0 {
		p["own_pods"] = sel.Matches(labels.Set(known[s.Namespace])) && ownPodsMatch(h.objects, backends[s.Namespace+"/"+s.Name].pods)
	}
	return n > 0
}

// podSources are the kinds that make pods, and pods themselves.
var podSources = []struct{ group, resource string }{
	{"", "pods"}, {"apps", "deployments"}, {"apps", "replicasets"}, {"apps", "statefulsets"}, {"apps", "daemonsets"}, {"batch", "jobs"}, {"batch", "cronjobs"},
}

func matchesRule(rules []admissionv1.RuleWithOperations, op admissionv1.OperationType, group, resource string) bool {
	return slices.ContainsFunc(rules, func(r admissionv1.RuleWithOperations) bool {
		return (r.Scope == nil || *r.Scope != admissionv1.ClusterScope) &&
			(slices.Contains(r.Operations, op) || slices.Contains(r.Operations, admissionv1.OperationAll)) &&
			(slices.Contains(r.APIGroups, group) || slices.Contains(r.APIGroups, "*")) &&
			slices.ContainsFunc(r.Resources, func(rule string) bool { return matchesResource(rule, resource) })
	})
}

// matchesResource compares like the API server: a rule without a slash is not asked
// for a subresource, and "pods/*" is asked for pods too.
func matchesResource(rule, resource string) bool {
	name, sub := splitSubresource(resource)
	ruleName, ruleSub := splitSubresource(rule)
	return (ruleName == "*" || ruleName == name) && (ruleSub == "*" || ruleSub == sub)
}

// ownPodsMatch needs a pod to look at when there is an objectSelector.
func ownPodsMatch(objects *metav1.LabelSelector, pods []*corev1.Pod) bool {
	if hookSelector(objects) == "" {
		return true
	}
	sel, err := metav1.LabelSelectorAsSelector(objects)
	return err == nil && slices.ContainsFunc(pods, func(p *corev1.Pod) bool { return sel.Matches(labels.Set(p.Labels)) })
}

func hookSelector(s *metav1.LabelSelector) string {
	if s == nil || len(s.MatchLabels)+len(s.MatchExpressions) == 0 {
		return ""
	}
	return metav1.FormatLabelSelector(s)
}

// labelsOfNamespaces returns the labels of one namespace, or of all of them.
func (c *run) labelsOfNamespaces(ctx context.Context, ns string) map[string]map[string]string {
	if ns != "" {
		if l := c.namespaceLabels(ctx, ns); l != nil {
			return map[string]map[string]string{ns: l}
		}
		return nil
	}
	list, err := AllNamespaces(ctx, c.client)
	if err != nil {
		c.unread(err, "namespaces", "")
		return nil
	}
	out := map[string]map[string]string{}
	for _, n := range list.Items {
		l := map[string]string{"kubernetes.io/metadata.name": n.Name}
		for k, v := range n.Labels {
			l[k] = v
		}
		out[n.Name] = l
	}
	return out
}

// caExpiry is when the last certificate of a bundle expires. One that is still
// valid is enough for the API server.
func caExpiry(bundle []byte) (time.Time, bool) {
	var last time.Time
	for {
		var block *pem.Block
		if block, bundle = pem.Decode(bundle); block == nil {
			return last, !last.IsZero()
		}
		if cert, err := x509.ParseCertificate(block.Bytes); err == nil && cert.NotAfter.After(last) {
			last = cert.NotAfter
		}
	}
}

// injected is the Certificate that a webhook gets its CA from.
func (c *run) injected(ctx context.Context, ref string) (name string, until time.Time, ok bool) {
	ns, name, found := strings.Cut(ref, "/")
	if !found {
		return "", time.Time{}, false
	}
	list, _ := c.custom(ctx, certificateGVR, ns)
	for i := range list {
		if list[i].GetName() == name {
			t, err := time.Parse(time.RFC3339, nested(list[i].Object, "status", "notAfter"))
			return name, t, err == nil
		}
	}
	return "", time.Time{}, false
}

var callingRE = regexp.MustCompile(`failed calling webhook "([^"]+)"`)

// blamedWebhooks looks up the webhooks that a refusal of the API server names.
func (c *run) blamedWebhooks(ctx context.Context, obs []model.Observation) []model.Observation {
	names := map[string]bool{}
	note := func(msg any) {
		if s, _ := msg.(string); s != "" {
			if m := callingRE.FindStringSubmatch(s); m != nil {
				names[m[1]] = true
			}
		}
	}
	for _, o := range obs {
		switch o.Kind {
		case "event.recorded":
			note(o.Payload["message"])
		case "deployment.state":
			for _, cond := range analyze.PayloadMaps(o.Payload, "conditions") {
				note(cond["message"])
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	out, err := c.webhookStates(ctx, "", func(n string) bool { return names[n] })
	c.unreadFor(err, "webhookconfigurations", "", "what is behind the webhook that refuses the pods", "")
	return out
}

// Risks reads what can break soon or can break something else: webhooks that
// cannot answer, and cert-manager Certificates. The scan uses it.
func Risks(ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface, ns string, now time.Time, certPercent int) (obs []model.Observation, unchecked []string) {
	c := New(client).WithDynamic(dyn).WithCertPercent(certPercent).newRun(now)
	hooks, err := c.webhookStates(ctx, ns, nil)
	if err != nil {
		unchecked = append(unchecked, Webhooks)
	}
	obs = append(hooks, c.allCertificates(ctx, ns)...)
	for _, b := range c.blind {
		what := b.resource
		if b.namespace != ns && b.namespace != "" {
			what += " in " + b.namespace // the Service of a webhook is somewhere else
		}
		if !slices.Contains(unchecked, what) {
			unchecked = append(unchecked, what)
		}
	}
	return obs, unchecked
}

// AllNamespaces lists the namespaces. The parts of a scan share the answer.
func AllNamespaces(ctx context.Context, client kubernetes.Interface) (*corev1.NamespaceList, error) {
	return collect.List(ctx, "namespaces", func() (*corev1.NamespaceList, error) {
		return client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	})
}

// scaledDownBehind names the Deployment that a Service without pods belongs to, when it
// was scaled to 0.
func (c *run) scaledDownBehind(ctx context.Context, ns, name string) string {
	svc := c.service(ctx, ns, name)
	if svc == nil || len(svc.Spec.Selector) == 0 {
		return ""
	}
	list, err := collect.List(ctx, "deployments/"+ns, func() (*appsv1.DeploymentList, error) {
		return c.client.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{Limit: podListCap})
	})
	if err != nil {
		c.unreadFor(err, "deployments", ns, "whether the workload behind a webhook is scaled to 0", needTrouble)
		return ""
	}
	for i := range list.Items {
		d := &list.Items[i]
		if d.Spec.Replicas != nil && *d.Spec.Replicas == 0 && labelsMatch(svc.Spec.Selector, d.Spec.Template.Labels) {
			return model.ResourceRef{Kind: "deployment", Namespace: ns, Name: d.Name}.String()
		}
	}
	return ""
}

// backendRefs names the workloads behind the Service of a webhook, and the custom
// resource that an operator made the Service for. A scan finds the cause there.
func backendRefs(svc *corev1.Service, pods []*corev1.Pod) []any {
	out := []any{}
	add := func(ref model.ResourceRef) {
		if s := ref.String(); !slices.Contains(out, any(s)) {
			out = append(out, s)
		}
	}
	for _, p := range pods {
		add(WorkloadOf(p))
	}
	if own := metav1.GetControllerOf(svc); own != nil {
		add(model.ResourceRef{Kind: strings.ToLower(own.Kind), Namespace: svc.Namespace, Name: own.Name})
	}
	return out
}

package upgrade

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
)

// checkWebhooks looks for webhooks that new pods or evictions wait for, and that do
// not answer now or that a drain takes away.
func (c *check) checkWebhooks(ctx context.Context) {
	hooks, err := k8scollect.PodHooks(ctx, c.client)
	c.gap("admission webhooks", "webhooks that refuse new pods while they restart", Hurts, err)
	services := map[string]*corev1.Service{}
	failed := map[string]bool{}
	unread := error(nil)
	for _, h := range hooks {
		key := h.Namespace + "/" + h.Service
		svc, asked := services[key]
		if !asked {
			s, err := c.client.CoreV1().Services(h.Namespace).Get(ctx, h.Service, metav1.GetOptions{})
			if err == nil {
				svc = s
			} else if !apierrors.IsNotFound(err) {
				unread, failed[key] = err, true
			}
			services[key] = svc
		}
		switch {
		case failed[key]:
		case svc == nil:
			c.down(ctx, h, fmt.Sprintf("its Service %s does not exist", key), kubectl("get service %s -n %s", h.Service, h.Namespace))
		case len(svc.Spec.Selector) > 0: // nobody can see here what is behind another one
			c.webhook(ctx, h, svc)
		}
	}
	c.gap("services", "webhooks that refuse new pods while they restart", Hurts, unread)
	if n := c.namespaces; n != nil && n.level != "" {
		c.gap("namespaces", "which pods a webhook matches", n.level, n.err)
	}
}

func (c *check) webhook(ctx context.Context, h k8scollect.PodHook, svc *corev1.Service) {
	var ready []*corev1.Pod
	any := false
	sel := labels.SelectorFromSet(svc.Spec.Selector)
	for _, p := range c.all {
		if p.Namespace == svc.Namespace && p.DeletionTimestamp == nil && sel.Matches(labels.Set(p.Labels)) {
			if any = true; podReady(p) {
				ready = append(ready, p)
			}
		}
	}
	look := kubectl("get endpointslices -l kubernetes.io/service-name=%s -n %s", h.Service, h.Namespace)
	if len(ready) == 0 {
		if any && svc.Spec.PublishNotReadyAddresses {
			c.unchecked("webhook "+h.Name, "its Service also has pods that are not ready", "whether it answers", Hurts)
			return
		}
		c.down(ctx, h, fmt.Sprintf("Service %s/%s has no ready pod", h.Namespace, h.Service), look)
		return
	}
	node := ready[0].Spec.NodeName
	for _, p := range ready {
		if p.Spec.NodeName != node || stays(p) {
			return
		}
	}
	if !c.targeted(node) {
		return
	}
	how := "one pod"
	if len(ready) > 1 {
		how = fmt.Sprintf("%d pods, all on node %s", len(ready), node)
	}
	f := Finding{Kind: "webhook-one-node", Level: Hurts, Target: h.Config, Who: setup, part: h.Namespace + "/" + h.Service + "/" + asked(h), names: []string{h.Name},
		Next: "run a second replica on another node before the upgrade"}
	own := ""
	if h.Creates && c.matchesOwn(ctx, h, ready[0]) {
		own = ". It matches its own pods too, so it may not come back by itself"
		f.Next = "keep the webhook away from its own namespace, and run a second replica on another node before the upgrade"
		f.part += "/own"
	}
	f.say = func(l []string) (string, string) {
		return fmt.Sprintf("Webhook %s has %s behind Service %s/%s. While it moves, the %s that the webhook matches are refused, because its failurePolicy is Fail", strings.Join(l, " and "), how, h.Namespace, h.Service, asked(h)) + own, look
	}
	for _, p := range ready {
		c.add(f, node, p)
	}
}

// asked says what the webhook is asked for.
func asked(h k8scollect.PodHook) string {
	switch {
	case h.Creates && h.Evicts:
		return "evictions and new pods"
	case h.Evicts:
		return "evictions"
	}
	return "new pods"
}

// down reports a webhook that does not answer already, when it matches something that
// the drain moves. Without evictions no drain ends, and without new pods the evicted
// ones do not come back.
func (c *check) down(ctx context.Context, h k8scollect.PodHook, why, look string) {
	f := Finding{Kind: "webhook-down", Level: Hurts, Target: h.Config, Who: setup, part: h.Namespace + "/" + h.Service, names: []string{h.Name},
		Next: "repair the webhook first, or remove it if nothing needs it any more"}
	then := "so evicted pods that it matches do not come back"
	if h.Evicts {
		f.Level, then = Blocks, "so the drain cannot evict the pods that it matches"
	}
	if h.Conditional {
		then += ". Its matchConditions are not read here, and can leave some of them out"
	}
	f.say = func(l []string) (string, string) {
		return fmt.Sprintf("Webhook %s does not answer, because %s. Its failurePolicy is Fail, %s", strings.Join(l, " and "), why, then), look
	}
	for _, n := range c.targets {
		for _, p := range c.moved(n.Name) {
			if p.DeletionTimestamp != nil {
				continue
			}
			set := p.Labels
			if h.Evicts { // the API sends the Eviction, which has no labels
				set = nil
			} else if metav1.GetControllerOf(p) == nil {
				continue // nothing makes it again anyway
			}
			if c.matches(ctx, h, p.Namespace, set, f.Level) {
				c.add(f, n.Name, p)
			}
		}
	}
}

func (c *check) matchesOwn(ctx context.Context, h k8scollect.PodHook, p *corev1.Pod) bool {
	return !h.Conditional && c.matches(ctx, h, p.Namespace, p.Labels, Note)
}

// namespaces are read once, because a server that hangs would hold up every webhook.
type namespaces struct {
	labels map[string]map[string]string
	err    error
	level  Level // the worst that was missed without them
}

// matches is false when nobody knows. The answer then names the namespaces as not
// read, and level says how much that can hide.
func (c *check) matches(ctx context.Context, h k8scollect.PodHook, ns string, set map[string]string, level Level) bool {
	if !fits(h.Objects, set) {
		return false
	}
	if h.Namespaces == nil || len(h.Namespaces.MatchLabels)+len(h.Namespaces.MatchExpressions) == 0 {
		return true
	}
	if c.namespaces == nil {
		c.namespaces = &namespaces{labels: map[string]map[string]string{}}
		list, err := c.client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
		if c.namespaces.err = err; err == nil {
			for _, n := range list.Items {
				c.namespaces.labels[n.Name] = n.Labels
			}
		}
	}
	have, ok := c.namespaces.labels[ns]
	if !ok {
		have = map[string]string{corev1.LabelMetadataName: ns} // every namespace has it
	}
	if c.namespaces.err != nil && !onlyByName(h.Namespaces) {
		if c.namespaces.level == "" || rank[level] > rank[c.namespaces.level] {
			c.namespaces.level = level
		}
		return false
	}
	return fits(h.Namespaces, have)
}

func fits(sel *metav1.LabelSelector, have map[string]string) bool {
	s, err := metav1.LabelSelectorAsSelector(sel)
	return sel == nil || err == nil && s.Matches(labels.Set(have))
}

// onlyByName reports a selector that needs nothing but the name of the namespace.
func onlyByName(sel *metav1.LabelSelector) bool {
	for k := range sel.MatchLabels {
		if k != corev1.LabelMetadataName {
			return false
		}
	}
	for _, e := range sel.MatchExpressions {
		if e.Key != corev1.LabelMetadataName {
			return false
		}
	}
	return true
}

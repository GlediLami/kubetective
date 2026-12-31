package kubernetes

import (
	"context"
	"net/netip"
	"sort"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// The rules of a NetworkPolicy are evaluated here the way the API defines them.
// Whether they are enforced depends on the network plugin, which the API does
// not tell. A policy is only evidence when the workload fails.

const dnsPort = 53

// policiesIn lists the network policies of a namespace, once per collection.
func (c *run) policiesIn(ctx context.Context, ns string) []netv1.NetworkPolicy {
	if l, ok := c.policies[ns]; ok {
		return l
	}
	var items []netv1.NetworkPolicy
	if list, err := collect.List(ctx, "networkpolicies/"+ns, func() (*netv1.NetworkPolicyList, error) {
		return c.client.NetworkingV1().NetworkPolicies(ns).List(ctx, metav1.ListOptions{})
	}); err == nil {
		items = list.Items
	} else {
		c.unreadFor(err, "networkpolicies", ns, lost("networkpolicies"), needTrouble)
	}
	c.policies[ns] = items
	return items
}

// namespaceLabels returns nil when they cannot be read.
func (c *run) namespaceLabels(ctx context.Context, ns string) map[string]string {
	if l, ok := c.nsLabels[ns]; ok {
		return l
	}
	l := map[string]string{"kubernetes.io/metadata.name": ns}
	if o, err := c.client.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); err == nil {
		for k, v := range o.Labels {
			l[k] = v
		}
	} else if !apierrors.IsNotFound(err) {
		c.unreadFor(err, "namespaces", ns, "whether a network policy selects the namespace", needTrouble)
		l = nil
	}
	c.nsLabels[ns] = l
	return l
}

// blockingPolicies names the policies that keep a pod from reaching another one
// on a port. It is empty when the traffic is allowed.
func (c *run) blockingPolicies(ctx context.Context, from, to *corev1.Pod, port intstr.IntOrString, proto corev1.Protocol) (names []string, direction string) {
	// Policies do not apply to pods on the host network in a portable way.
	if from.Spec.HostNetwork || to.Spec.HostNetwork {
		return nil, ""
	}
	check := func(dir netv1.PolicyType, subject, peer *corev1.Pod) []string {
		var selecting []string
		for _, p := range c.policiesIn(ctx, subject.Namespace) {
			if !applies(&p, dir) || !selects(&p.Spec.PodSelector, subject.Labels) {
				continue
			}
			selecting = append(selecting, p.Name)
			if dir == netv1.PolicyTypeIngress {
				for _, r := range p.Spec.Ingress {
					if c.peerMatches(ctx, p.Namespace, r.From, peer) && portMatches(r.Ports, port, proto, to) {
						return nil
					}
				}
				continue
			}
			for _, r := range p.Spec.Egress {
				if c.peerMatches(ctx, p.Namespace, r.To, peer) && portMatches(r.Ports, port, proto, to) {
					return nil
				}
			}
		}
		sort.Strings(selecting)
		return selecting
	}
	if n := check(netv1.PolicyTypeEgress, from, to); len(n) > 0 {
		return n, "egress"
	}
	if n := check(netv1.PolicyTypeIngress, to, from); len(n) > 0 {
		return n, "ingress"
	}
	return nil, ""
}

func applies(p *netv1.NetworkPolicy, dir netv1.PolicyType) bool {
	if len(p.Spec.PolicyTypes) == 0 { // the API server fills this in
		return dir == netv1.PolicyTypeIngress || len(p.Spec.Egress) > 0
	}
	for _, t := range p.Spec.PolicyTypes {
		if t == dir {
			return true
		}
	}
	return false
}

func selects(s *metav1.LabelSelector, l map[string]string) bool {
	sel, err := metav1.LabelSelectorAsSelector(s)
	return err == nil && sel.Matches(labels.Set(l))
}

func (c *run) peerMatches(ctx context.Context, policyNS string, peers []netv1.NetworkPolicyPeer, pod *corev1.Pod) bool {
	if len(peers) == 0 {
		return true
	}
	for _, p := range peers {
		switch {
		case p.IPBlock != nil:
			// Plugins differ in whether an address range covers pods. Counting it
			// as allowed avoids blaming a policy that may be fine.
			if inBlock(p.IPBlock, pod.Status.PodIP) {
				return true
			}
		case p.NamespaceSelector == nil:
			if pod.Namespace == policyNS && selects(p.PodSelector, pod.Labels) {
				return true
			}
		default:
			l := c.namespaceLabels(ctx, pod.Namespace)
			// With unknown labels the peer may be the one that is allowed.
			if (l == nil || selects(p.NamespaceSelector, l)) && (p.PodSelector == nil || selects(p.PodSelector, pod.Labels)) {
				return true
			}
		}
	}
	return false
}

func inBlock(b *netv1.IPBlock, ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return true // no address yet, so nothing is known
	}
	in := func(cidr string) bool {
		p, err := netip.ParsePrefix(cidr)
		return err == nil && p.Contains(addr)
	}
	if !in(b.CIDR) {
		return false
	}
	for _, e := range b.Except {
		if in(e) {
			return false
		}
	}
	return true
}

func portMatches(ports []netv1.NetworkPolicyPort, port intstr.IntOrString, proto corev1.Protocol, to *corev1.Pod) bool {
	if len(ports) == 0 {
		return true
	}
	number := containerPort(to, port)
	for _, p := range ports {
		want := corev1.ProtocolTCP
		if p.Protocol != nil {
			want = *p.Protocol
		}
		switch {
		case want != proto:
		case p.Port == nil:
			return true
		case number == 0:
			return true // a name nobody declares: nothing to compare
		case p.EndPort != nil:
			if number >= p.Port.IntVal && number <= *p.EndPort {
				return true
			}
		case containerPort(to, *p.Port) == number:
			return true
		}
	}
	return false
}

// containerPort resolves a port name on a pod. It returns 0 for an unknown name.
func containerPort(pod *corev1.Pod, port intstr.IntOrString) int32 {
	if port.Type == intstr.Int {
		return port.IntVal
	}
	for _, list := range [][]corev1.Container{pod.Spec.Containers, pod.Spec.InitContainers} {
		for i := range list {
			for _, p := range list[i].Ports {
				if p.Name == port.StrVal {
					return p.ContainerPort
				}
			}
		}
	}
	return 0
}

// serviceBlocked reports the policies that keep a pod from every pod and every
// port of a service. If one way is open, the service counts as reachable.
func (c *run) serviceBlocked(ctx context.Context, pod *corev1.Pod, svc *corev1.Service) (names []string, direction string) {
	behind := c.podsSelectedBy(ctx, svc)
	if len(behind) == 0 || len(svc.Spec.Ports) == 0 {
		return nil, ""
	}
	for _, to := range behind {
		for _, sp := range svc.Spec.Ports {
			target := sp.TargetPort
			if target.Type == intstr.Int && target.IntVal == 0 {
				target = intstr.FromInt32(sp.Port)
			}
			proto := sp.Protocol
			if proto == "" {
				proto = corev1.ProtocolTCP
			}
			n, d := c.blockingPolicies(ctx, pod, to, target, proto)
			if len(n) == 0 {
				return nil, ""
			}
			names, direction = n, d
		}
	}
	return names, direction
}

// limitsEgress reports whether a policy limits what a pod may call.
func (c *run) limitsEgress(ctx context.Context, pod *corev1.Pod) bool {
	for _, p := range c.policiesIn(ctx, pod.Namespace) {
		if applies(&p, netv1.PolicyTypeEgress) && selects(&p.Spec.PodSelector, pod.Labels) {
			return true
		}
	}
	return false
}

// dnsBlocked reports policies that keep a pod from asking the cluster DNS. It is
// the usual surprise of the first egress policy in a namespace.
func (c *run) dnsBlocked(ctx context.Context, pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef) []model.Observation {
	if p := pod.Spec.DNSPolicy; asksTheNode(pod) || (p != "" && p != corev1.DNSClusterFirst) || len(c.policiesIn(ctx, pod.Namespace)) == 0 {
		return nil
	}
	pods, err := c.listPods(ctx, "kube-system")
	if err != nil {
		if c.limitsEgress(ctx, pod) {
			c.unreadFor(err, "pods", "kube-system", "whether a network policy blocks DNS", needTrouble)
		}
		return nil
	}
	var names []string
	for i := range pods {
		if pods[i].Labels["k8s-app"] != "kube-dns" {
			continue
		}
		for _, proto := range []corev1.Protocol{corev1.ProtocolUDP, corev1.ProtocolTCP} {
			n, dir := c.blockingPolicies(ctx, pod, &pods[i], intstr.FromInt32(dnsPort), proto)
			if len(n) == 0 || dir != "egress" {
				return nil
			}
			names = n
		}
	}
	if len(names) == 0 {
		return nil
	}
	return []model.Observation{collect.NewObservation("network.dns", ref, pod.CreationTimestamp.Time, res, map[string]any{"blocked_by": names}, 1.0)}
}

package upgrade

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
)

// Why a node cannot take a pod, in the order in which it is asked.
const (
	offLabels = "labels"
	offVolume = "volume"
	offTaint  = "taint"
	offSize   = "size"
	offApart  = "apart"
	offSpace  = "space"
)

var offText = map[string]string{
	offLabels: "other labels than it asks for",
	offVolume: "out of reach of its volume",
	offTaint:  "a taint it does not tolerate",
	offSize:   "too small for its requests",
	offApart:  "a pod or port that it cannot share a node with",
	offSpace:  "not enough free CPU, memory or devices",
}

// checkRoom asks for every pod whether another node could take it now. The other
// nodes are the ones that are ready and not cordoned.
func (c *check) checkRoom() {
	for _, n := range c.targets {
		var others []*corev1.Node
		for _, o := range c.nodes {
			if o.Name != n.Name && !o.Spec.Unschedulable && readiness(o) == corev1.ConditionTrue {
				others = append(others, o)
			}
		}
		pods := c.moved(n.Name)
		if len(pods) == 0 {
			continue
		}
		if len(others) == 0 {
			c.stuck[n.Name] = pods
			c.add(Finding{Kind: "only-node", Level: Hurts, Target: model.ResourceRef{Kind: "node", Name: n.Name}, Who: platform,
				Text: fmt.Sprintf("No other node is ready and open, so the %d pod(s) of node %s wait until it is back", len(pods), n.Name),
				Next: "add a node before the upgrade", Check: "kubectl get nodes"}, n.Name, nil)
			continue
		}
		var fitting []*corev1.Pod
		open := map[string]*corev1.Node{}
		for _, p := range pods {
			if p.DeletionTimestamp != nil {
				continue
			}
			why, takes := c.compare(p, others)
			if len(takes) == 0 {
				c.stuck[n.Name] = append(c.stuck[n.Name], p)
				c.nowhere(p, n.Name, why, others)
				continue
			}
			fitting = append(fitting, p)
			for _, o := range takes {
				open[o.Name] = o
			}
		}
		c.together(n.Name, fitting, open)
	}
}

// compare returns the nodes that could take the pod, and counts why the others
// cannot.
func (c *check) compare(p *corev1.Pod, others []*corev1.Node) (why map[string]int, takes []*corev1.Node) {
	why = map[string]int{}
	for _, o := range others {
		if r := c.keepsOff(p, o); r != "" {
			why[r]++
		} else {
			takes = append(takes, o)
		}
	}
	return why, takes
}

func (c *check) keepsOff(p *corev1.Pod, n *corev1.Node) string {
	if !k8scollect.NodeSelected(p, n) {
		return offLabels
	}
	for i := range p.Spec.Volumes {
		if pv := c.volumeOf(p, &p.Spec.Volumes[i]); pv != nil && !k8scollect.VolumeReaches(pv, n) {
			return offVolume
		}
	}
	if k8scollect.Untolerated(p, n) != "" {
		return offTaint
	}
	want := k8scollect.Requests(p)
	for name, q := range want {
		if q.Cmp(n.Status.Allocatable[name]) > 0 {
			return offSize
		}
	}
	if c.apart(p, n) {
		return offApart
	}
	for name, q := range want {
		if q.Cmp(c.free[n.Name][name]) > 0 {
			return offSpace
		}
	}
	if max := n.Status.Allocatable.Pods(); !max.IsZero() && int64(len(c.pods[n.Name])) >= max.Value() {
		return offSpace
	}
	return ""
}

// apart reports a host port that is taken, or a required anti-affinity that a pod
// on the node, or in its zone, breaks.
func (c *check) apart(p *corev1.Pod, n *corev1.Node) bool {
	ports := k8scollect.HostPorts(p)
	for _, o := range c.pods[n.Name] {
		for port := range k8scollect.HostPorts(o) {
			if ports[port] {
				return true
			}
		}
	}
	if p.Spec.Affinity == nil || p.Spec.Affinity.PodAntiAffinity == nil {
		return false
	}
	for _, t := range p.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution {
		zone, ok := n.Labels[t.TopologyKey]
		if !ok || len(t.MatchLabelKeys)+len(t.MismatchLabelKeys) > 0 {
			continue // nothing that these facts can prove
		}
		for _, o := range c.nodes {
			if o.Labels[t.TopologyKey] == zone && c.runs(o.Name, p, t) {
				return true
			}
		}
	}
	return false
}

func (c *check) runs(node string, p *corev1.Pod, t corev1.PodAffinityTerm) bool {
	sel, err := metav1.LabelSelectorAsSelector(t.LabelSelector)
	if err != nil {
		return false
	}
	in := map[string]bool{}
	for _, ns := range t.Namespaces {
		in[ns] = true
	}
	if len(in) == 0 && t.NamespaceSelector == nil {
		in[p.Namespace] = true
	}
	for _, o := range c.pods[node] {
		if o.UID == p.UID && o.Name == p.Name && o.Namespace == p.Namespace {
			continue
		}
		if in[o.Namespace] && sel.Matches(labels.Set(o.Labels)) {
			return true
		}
	}
	return false
}

func (c *check) nowhere(p *corev1.Pod, node string, why map[string]int, others []*corev1.Node) {
	w := k8scollect.WorkloadOf(p)
	if c.keepsLocal(p) {
		return // the finding about its volume says the same, and more
	}
	var parts []string
	for r, n := range why {
		parts = append(parts, fmt.Sprintf("%s (%d)", offText[r], n))
	}
	sort.Strings(parts)
	f := Finding{Kind: "no-other-node", Level: Hurts, Target: w, Who: unclear("More room, other rules for the pod or another node can solve it."),
		Text: fmt.Sprintf("Pod %s fits on none of the %d other node(s): %s. It waits until its node is back or a new one comes", p.Name, len(others), strings.Join(parts, ", ")),
		Next: "make room on another node, or change what the pod asks for", Check: kubectl("get pod %s -n %s -o wide", p.Name, p.Namespace)}
	if why[offSpace]+why[offSize] == 0 {
		f.Next = "add a node that has what the pod asks for, or change its rules"
	}
	if why[offSpace] > 0 && c.displaces(p, others) {
		f.Level = Note
		f.Text = fmt.Sprintf("Pod %s fits on another node only when a pod with a lower priority leaves it", p.Name)
	}
	c.add(f, node, p)
}

func (c *check) keepsLocal(p *corev1.Pod) bool {
	for i := range p.Spec.Volumes {
		if pv := c.volumeOf(p, &p.Spec.Volumes[i]); pv != nil && local(pv) {
			return true
		}
	}
	return false
}

func priority(p *corev1.Pod) int32 {
	if p.Spec.Priority == nil {
		return 0
	}
	return *p.Spec.Priority
}

func (c *check) displaces(p *corev1.Pod, others []*corev1.Node) bool {
	if pol := p.Spec.PreemptionPolicy; pol != nil && *pol == corev1.PreemptNever {
		return false
	}
	for _, n := range others {
		if c.keepsOff(p, n) != offSpace {
			continue
		}
		for _, o := range c.pods[n.Name] {
			if priority(o) < priority(p) {
				return true
			}
		}
	}
	return false
}

// together compares the sum of the requests with the sum of the free room. More
// than that would be a guess about the scheduler.
func (c *check) together(node string, pods []*corev1.Pod, open map[string]*corev1.Node) {
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		var need, free resource.Quantity
		for _, p := range pods {
			need.Add(k8scollect.Requests(p)[name])
		}
		for n := range open {
			if q := c.free[n][name]; q.Sign() > 0 {
				free.Add(q)
			}
		}
		if need.Cmp(free) <= 0 {
			continue
		}
		c.add(Finding{Kind: "not-enough-room", Level: Hurts, Target: model.ResourceRef{Kind: "node", Name: node}, Who: unclear("More nodes or smaller requests can solve it."),
			Text: fmt.Sprintf("The pods of node %s ask for %s, and the other nodes that could take them have %s left. Some of them wait until the node is back", node, amount(name, need), amount(name, free)),
			Next: "add a node before the upgrade", Check: kubectl("describe node %s", node)}, node, nil)
		return
	}
}

func amount(name corev1.ResourceName, q resource.Quantity) string {
	if name == corev1.ResourceCPU {
		return fmt.Sprintf("%.1f CPU", q.AsApproximateFloat64())
	}
	return fmt.Sprintf("%.1f GiB of memory", q.AsApproximateFloat64()/(1<<30))
}

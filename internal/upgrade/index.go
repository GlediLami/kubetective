package upgrade

import (
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
)

// index holds what the comparison of every pod with every node needs, read from the
// objects once. A cluster has millions of such pairs.
type index struct {
	nodes  map[string]*corev1.Node
	ports  map[string]map[string]bool // host ports in use, by node
	wants  map[*corev1.Pod]*wants
	all    []*corev1.Pod
	labels map[string][]*corev1.Pod // by namespace and one label
	spaces map[string][]*corev1.Pod // by namespace
	terms  map[string]*term
}

// wants is what a pod asks of a node.
type wants struct {
	requests corev1.ResourceList
	ports    map[string]bool
	apart    []apartFrom
}

// term is an anti-affinity that many pods can share.
type term struct {
	key  string
	pods map[string]int // the pods it matches, by the value of the topology key
}

type apartFrom struct {
	*term
	itself bool // the pod matches its own term
}

func (c *check) newIndex() *index {
	x := &index{nodes: map[string]*corev1.Node{}, ports: map[string]map[string]bool{}, wants: map[*corev1.Pod]*wants{},
		labels: map[string][]*corev1.Pod{}, spaces: map[string][]*corev1.Pod{}, terms: map[string]*term{}}
	for _, n := range c.nodes {
		x.nodes[n.Name] = n
		for _, p := range c.pods[n.Name] {
			x.all = append(x.all, p)
			x.spaces[p.Namespace] = append(x.spaces[p.Namespace], p)
			for k, v := range p.Labels {
				l := label(p.Namespace, k, v)
				x.labels[l] = append(x.labels[l], p)
			}
			for port := range k8scollect.HostPorts(p) {
				if x.ports[n.Name] == nil {
					x.ports[n.Name] = map[string]bool{}
				}
				x.ports[n.Name][port] = true
			}
		}
	}
	return x
}

func label(ns, k, v string) string { return ns + "\x00" + k + "\x00" + v }

func (x *index) of(p *corev1.Pod) *wants {
	if w := x.wants[p]; w != nil {
		return w
	}
	w := &wants{requests: k8scollect.Requests(p), ports: k8scollect.HostPorts(p)}
	if p.Spec.Affinity != nil && p.Spec.Affinity.PodAntiAffinity != nil {
		for i := range p.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution {
			if t, ok := x.apart(p, &p.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution[i]); ok {
				w.apart = append(w.apart, t)
			}
		}
	}
	x.wants[p] = w
	return w
}

// apart is not ok for a term that these facts cannot decide.
func (x *index) apart(p *corev1.Pod, t *corev1.PodAffinityTerm) (apartFrom, bool) {
	sel, err := metav1.LabelSelectorAsSelector(t.LabelSelector)
	if err != nil || len(t.MatchLabelKeys)+len(t.MismatchLabelKeys) > 0 {
		return apartFrom{}, false
	}
	in := slices.Clone(t.Namespaces)
	if len(in) == 0 && t.NamespaceSelector == nil {
		in = []string{p.Namespace}
	}
	everywhere := t.NamespaceSelector != nil && len(t.NamespaceSelector.MatchLabels)+len(t.NamespaceSelector.MatchExpressions) == 0
	slices.Sort(in)
	in = slices.Compact(in)
	key := t.TopologyKey + "\x00" + sel.String() + "\x00" + strings.Join(in, ",")
	if everywhere {
		key += "\x00*"
	}
	out := x.terms[key]
	if out == nil {
		out = &term{key: t.TopologyKey, pods: map[string]int{}}
		for _, o := range x.candidates(t.LabelSelector, in, everywhere) {
			if zone, ok := x.nodes[o.Spec.NodeName].Labels[t.TopologyKey]; ok && sel.Matches(labels.Set(o.Labels)) {
				out.pods[zone]++
			}
		}
		x.terms[key] = out
	}
	return apartFrom{term: out, itself: (everywhere || slices.Contains(in, p.Namespace)) && sel.Matches(labels.Set(p.Labels))}, true
}

// candidates are the pods that can match, found by one of the labels if there is any.
func (x *index) candidates(sel *metav1.LabelSelector, in []string, everywhere bool) (out []*corev1.Pod) {
	if everywhere {
		return x.all
	}
	for _, ns := range in {
		best := x.spaces[ns]
		if sel != nil {
			for k, v := range sel.MatchLabels {
				if l := x.labels[label(ns, k, v)]; len(l) < len(best) {
					best = l
				}
			}
		}
		out = append(out, best...)
	}
	return out
}

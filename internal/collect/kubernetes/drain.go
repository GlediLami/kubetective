package kubernetes

import (
	"context"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/model"
)

// What the check before an upgrade shares with the investigation of a pod or a
// node, so that both compare pods and nodes in the same way.

// Requests is what the scheduler reserves for a pod.
func Requests(pod *corev1.Pod) corev1.ResourceList { return podRequests(pod) }

// HostPorts lists the ports a pod opens on its node.
func HostPorts(pod *corev1.Pod) map[string]bool { return hostPorts(pod) }

// NodeSelected reports whether the labels of a node are the ones the pod asks for.
func NodeSelected(pod *corev1.Pod, n *corev1.Node) bool { return nodeSelected(pod, n) }

// Untolerated returns the first taint that keeps the pod off a node.
func Untolerated(pod *corev1.Pod, n *corev1.Node) string { return untolerated(pod, n) }

// VolumeReaches reports whether a volume can be used on a node.
func VolumeReaches(pv *corev1.PersistentVolume, n *corev1.Node) bool {
	if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
		return true
	}
	for _, t := range pv.Spec.NodeAffinity.Required.NodeSelectorTerms {
		if expressionsMatch(t.MatchExpressions, n.Labels) && expressionsMatch(t.MatchFields, map[string]string{"metadata.name": n.Name}) {
			return true
		}
	}
	return false
}

// PodHook is an admission webhook that a drain needs, because it is asked for new
// pods or for evictions, and refuses them when it does not answer.
type PodHook struct {
	Config      model.ResourceRef
	Name        string
	Namespace   string // of its Service
	Service     string
	Creates     bool // it is asked for new pods
	Evicts      bool // it is asked for evictions
	Namespaces  *metav1.LabelSelector
	Objects     *metav1.LabelSelector
	Conditional bool // it has matchConditions, which nobody evaluates here
}

// PodHooks lists them. One with a URL is left out, because nobody can see what is
// behind it.
func PodHooks(ctx context.Context, client kubernetes.Interface) ([]PodHook, error) {
	hooks, err := New(client).newRun(time.Time{}).listHooks(ctx)
	var out []PodHook
	for _, h := range hooks {
		s := h.client.Service
		creates, evicts := matchesRule(h.rules, admissionv1.Create, "", "pods"), matchesRule(h.rules, admissionv1.Create, "", "pods/eviction")
		if h.fail && s != nil && (creates || evicts) {
			out = append(out, PodHook{Config: model.ResourceRef{Kind: h.kind, Name: h.config}, Name: h.name, Namespace: s.Namespace, Service: s.Name,
				Creates: creates, Evicts: evicts, Namespaces: h.namespaces, Objects: h.objects, Conditional: len(h.conditions) > 0})
		}
	}
	return out, err
}

// Attachment is a volume at a node.
type Attachment struct {
	Node, Volume, Driver string
	Problem              string // attach | detach | ""
	Message              string
	Age                  time.Duration
}

// Attachments lists the volumes of all nodes.
func Attachments(ctx context.Context, client kubernetes.Interface, now time.Time) ([]Attachment, error) {
	list, err := client.StorageV1().VolumeAttachments().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []Attachment
	for i := range list.Items {
		v := &list.Items[i]
		a := Attachment{Node: v.Spec.NodeName, Driver: v.Spec.Attacher}
		if n := v.Spec.Source.PersistentVolumeName; n != nil {
			a.Volume = *n
		}
		if p, _ := attachmentProblem(v, now); p != nil {
			a.Problem, _ = p["problem"].(string)
			a.Message, _ = p["message"].(string)
			s, _ := p["age_seconds"].(int64)
			a.Age = time.Duration(s) * time.Second
		}
		out = append(out, a)
	}
	return out, nil
}

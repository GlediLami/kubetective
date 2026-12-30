package alertgroup

import (
	"context"
	"net"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/alert"
)

// Cluster reads what tells which node a machine is.
type Cluster struct {
	// Nodes is false when they could not all be read.
	Nodes func(ctx context.Context) ([]corev1.Node, bool)
	Pod   func(ctx context.Context, ns, name string) (*corev1.Pod, error)
}

// FindNodes gives the alerts about a machine the node that it is. An alert whose node
// is not found has no target and a reason, and never the pod of the exporter.
func FindNodes(ctx context.Context, p *alert.Payload, c Cluster) *alert.Payload {
	var nodes []corev1.Node
	asked, known := false, false
	return p.WithNodes(func(h alert.Host) (string, string) {
		if !asked {
			asked = true
			nodes, known = c.Nodes(ctx)
		}
		// An address or a name that the node itself has is the most certain. The pod
		// comes last, because a new one can have another name by now.
		for _, s := range []string{h.Instance, h.Nodename} {
			if name := nodeCalled(nodes, s); name != "" {
				return name, ""
			}
		}
		if h.Pod != "" {
			if pod, err := c.Pod(ctx, h.Namespace, h.Pod); err == nil && pod != nil && pod.Spec.NodeName != "" {
				return pod.Spec.NodeName, ""
			}
		}
		if !known {
			return "", "it is about a machine, and the nodes could not be read to find which one it is"
		}
		return "", "it is about a machine, and no node of this cluster has the name or address in its labels"
	})
}

// nodeCalled is the one node with this name or address.
func nodeCalled(nodes []corev1.Node, s string) string {
	if s == "" {
		return ""
	}
	ip, found := net.ParseIP(s), ""
	for i := range nodes {
		n := &nodes[i]
		if n.Name == s {
			return n.Name
		}
		if n.Labels[corev1.LabelHostname] != s && !slices.ContainsFunc(n.Status.Addresses, func(a corev1.NodeAddress) bool {
			return strings.EqualFold(a.Address, s) || ip != nil && ip.Equal(net.ParseIP(a.Address))
		}) {
			continue
		}
		if found != "" {
			return "" // two nodes with one address say nothing
		}
		found = n.Name
	}
	return found
}

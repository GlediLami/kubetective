package alertgroup

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
)

func nodeAt(name, ip string) corev1.Node {
	return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{corev1.LabelHostname: name + ".example.com"}},
		Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: ip}}}}
}

func TestFindNodes(t *testing.T) {
	all := []corev1.Node{nodeAt("worker-1", "10.0.1.7"), nodeAt("worker-2", "10.0.1.8"), nodeAt("worker-3", "fd00::7"), nodeAt("twin-a", "10.0.1.9"), nodeAt("twin-b", "10.0.1.9")}
	pod := &corev1.Pod{Spec: corev1.PodSpec{NodeName: "worker-2"}}
	exporter := func(h alert.Host) alert.Host { h.Namespace, h.Pod = "monitoring", "ne-1"; return h }
	for name, c := range map[string]struct {
		host      alert.Host
		forbidden bool
		pod       *corev1.Pod
		node, why string
	}{
		"address":                       {alert.Host{Instance: "10.0.1.7"}, false, nil, "worker-1", ""},
		"address, written differently":  {alert.Host{Instance: "fd00:0::7"}, false, nil, "worker-3", ""},
		"name":                          {alert.Host{Instance: "worker-2"}, false, nil, "worker-2", ""},
		"host name":                     {alert.Host{Nodename: "worker-2.example.com"}, false, nil, "worker-2", ""},
		"the address before the pod":    {exporter(alert.Host{Instance: "10.0.1.7"}), false, pod, "worker-1", ""},
		"the address of the pod itself": {exporter(alert.Host{Instance: "10.244.1.9"}), false, pod, "worker-2", ""},
		"nodes cannot be read":          {exporter(alert.Host{Instance: "10.0.1.7"}), true, pod, "worker-2", ""},
		"nothing can be read":           {exporter(alert.Host{Instance: "10.0.1.7"}), true, nil, "", "the nodes could not be read"},
		"a machine outside":             {exporter(alert.Host{Instance: "192.168.0.4"}), false, nil, "", "no node of this cluster"},
		"two nodes with one address":    {alert.Host{Instance: "10.0.1.9"}, false, nil, "", "no node of this cluster"},
		"a pod without a node":          {exporter(alert.Host{}), false, &corev1.Pod{}, "", "no node of this cluster"},
	} {
		c0 := Cluster{
			Nodes: func(context.Context) ([]corev1.Node, bool) {
				if c.forbidden {
					return nil, false
				}
				return all, true
			},
			Pod: func(context.Context, string, string) (*corev1.Pod, error) {
				if c.pod == nil {
					return nil, errors.New("not found")
				}
				return c.pod, nil
			},
		}
		first := model.ResourceRef{Kind: "node", Name: "x"}
		p := &alert.Payload{Target: first, AlertName: "NodeClockSkewDetected", Alerts: []alert.Single{{Name: "NodeClockSkewDetected", Target: first, Host: c.host}}}
		got := FindNodes(context.Background(), p, c0)
		if got.Target.Name != c.node || c.node != "" && got.Target.Kind != "node" || !strings.Contains(got.Alerts[0].Why, c.why) || (got.Alerts[0].Why == "") != (c.why == "") {
			t.Errorf("%s: %s, %q", name, got.Target, got.Alerts[0].Why)
		}
		if p.Target != first || p.Alerts[0].Target != first {
			t.Errorf("%s: the payload changed", name)
		}
	}
}

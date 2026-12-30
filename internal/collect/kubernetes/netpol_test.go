package kubernetes

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
)

func polPod(ns, name string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{"app": name}},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Ports: []corev1.ContainerPort{{Name: "redis", ContainerPort: 6379}}}}},
		Status: corev1.PodStatus{PodIP: "10.0.0.7"}}
}

func app(name string) *metav1.LabelSelector {
	return &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}
}

func policy(ns, name string, spec netv1.NetworkPolicySpec) *netv1.NetworkPolicy {
	return &netv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: spec}
}

func ingressFrom(peers []netv1.NetworkPolicyPeer, ports ...netv1.NetworkPolicyPort) netv1.NetworkPolicySpec {
	return netv1.NetworkPolicySpec{PodSelector: *app("db"), PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress},
		Ingress: []netv1.NetworkPolicyIngressRule{{From: peers, Ports: ports}}}
}

func TestBlockingPolicies(t *testing.T) {
	port := func(p intstr.IntOrString) netv1.NetworkPolicyPort { return netv1.NetworkPolicyPort{Port: &p} }
	end, udp := int32(6400), corev1.ProtocolUDP
	team := &metav1.LabelSelector{MatchLabels: map[string]string{"team": "shop"}}
	cases := []struct {
		name  string
		pols  []*netv1.NetworkPolicy
		block string // the direction, or empty
	}{
		{"no policy", nil, ""},
		{"deny all", []*netv1.NetworkPolicy{policy("b", "p", netv1.NetworkPolicySpec{PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeIngress}})}, "ingress"},
		{"selects another pod", []*netv1.NetworkPolicy{policy("b", "p", netv1.NetworkPolicySpec{PodSelector: *app("other")})}, ""},
		{"allows everybody", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom(nil))}, ""},
		{"same labels, other namespace", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom([]netv1.NetworkPolicyPeer{{PodSelector: app("web")}}))}, "ingress"},
		{"namespace by label", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom([]netv1.NetworkPolicyPeer{{NamespaceSelector: team}}))}, ""},
		{"namespace and pod", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom([]netv1.NetworkPolicyPeer{{NamespaceSelector: team, PodSelector: app("other")}}))}, "ingress"},
		{"wrong port", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom(nil, port(intstr.FromInt32(80))))}, "ingress"},
		{"named port", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom(nil, port(intstr.FromString("redis"))))}, ""},
		{"port range", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom(nil, netv1.NetworkPolicyPort{Port: ptrTo(intstr.FromInt32(6000)), EndPort: &end}))}, ""},
		{"UDP only", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom(nil, netv1.NetworkPolicyPort{Protocol: &udp}))}, "ingress"},
		{"address range", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom([]netv1.NetworkPolicyPeer{{IPBlock: &netv1.IPBlock{CIDR: "10.0.0.0/8"}}}))}, ""},
		{"address range except it", []*netv1.NetworkPolicy{policy("b", "p", ingressFrom([]netv1.NetworkPolicyPeer{{IPBlock: &netv1.IPBlock{CIDR: "10.0.0.0/8", Except: []string{"10.0.0.0/24"}}}}))}, "ingress"},
		{"one of two allows", []*netv1.NetworkPolicy{policy("b", "deny", ingressFrom([]netv1.NetworkPolicyPeer{{PodSelector: app("x")}})), policy("b", "open", ingressFrom(nil))}, ""},
		{"egress", []*netv1.NetworkPolicy{policy("a", "p", netv1.NetworkPolicySpec{PodSelector: *app("web"), PolicyTypes: []netv1.PolicyType{netv1.PolicyTypeEgress}})}, "egress"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			objs := []runtime.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "a", Labels: map[string]string{"team": "shop"}}}}
			for _, p := range tc.pols {
				objs = append(objs, p)
			}
			c := New(fake.NewSimpleClientset(objs...)).newRun(time.Now())
			names, dir := c.blockingPolicies(context.Background(), polPod("a", "web"), polPod("b", "db"), intstr.FromInt32(6379), corev1.ProtocolTCP)
			if dir != tc.block || (len(names) > 0) != (tc.block != "") {
				t.Errorf("blocked by %v (%q), want %q", names, dir, tc.block)
			}
		})
	}
}

func ptrTo[T any](v T) *T { return &v }

// TestConfigMapDependency: a service named in a ConfigMap is found, however the
// pod reads it, and its other values stay out of the record.
func TestConfigMapDependency(t *testing.T) {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "cfg"}, Data: map[string]string{
		"DB_HOST": "db", "PASSWORD": "hunter2", "app.yaml": "log: info\ndatabase:\n  host: db\n  password: hunter2\n"}}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "db"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "db"}}}
	source := corev1.LocalObjectReference{Name: "cfg"}
	for name, mount := range map[string]func(*corev1.PodSpec){
		"valueFrom": func(s *corev1.PodSpec) {
			s.Containers[0].Env = []corev1.EnvVar{{Name: "DB_HOST", ValueFrom: &corev1.EnvVarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{LocalObjectReference: source, Key: "DB_HOST"}}}}
		},
		"envFrom": func(s *corev1.PodSpec) {
			s.Containers[0].EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: source}}}
		},
		"volume": func(s *corev1.PodSpec) {
			s.Volumes = []corev1.Volume{{VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: source}}}}
		},
	} {
		pod := polPod("a", "web")
		mount(&pod.Spec)
		c := New(fake.NewSimpleClientset(cm, svc, pod)).newRun(time.Now())
		refs := c.references(context.Background(), pod, true)
		if len(refs) != 1 || refs[0].viaKind != "config" {
			t.Errorf("%s: %+v", name, refs)
			continue
		}
		if s := refs[0].via; s != "key DB_HOST of ConfigMap cfg" && s != "key app.yaml of ConfigMap cfg" {
			t.Errorf("%s: via %q", name, s)
		}
	}
}

// TestConfigMapsOfOthersStayUnread: looking for callers of a service must not
// read the ConfigMaps of healthy pods.
func TestConfigMapsOfOthersStayUnread(t *testing.T) {
	db, caller := polPod("a", "db"), polPod("a", "caller")
	for _, p := range []*corev1.Pod{db, caller} {
		p.Status.Phase = corev1.PodRunning
	}
	caller.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}}}
	client := fake.NewSimpleClientset(db, caller, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "db"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "db"}}})
	New(client).newRun(time.Now()).dependentObservations(context.Background(), "a", []*corev1.Pod{db}, model.SourceRef{})
	for _, a := range client.Actions() {
		if a.GetResource().Resource == "configmaps" || a.GetResource().Resource == "secrets" {
			t.Errorf("%s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
}

// Kubernetes writes no Endpoints for a Service without a selector. The addresses
// can be in an EndpointSlice, so "0 ready" would blame a service that works.
func TestUpstreamWithoutASelectorIsUnknown(t *testing.T) {
	facts := func(selector map[string]string) []model.Observation {
		cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "cfg"}, Data: map[string]string{"DB_HOST": "db"}}
		svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "db"}, Spec: corev1.ServiceSpec{Selector: selector}}
		pod := polPod("a", "web")
		pod.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}}}
		c := New(fake.NewSimpleClientset(cm, svc, pod)).newRun(time.Now())
		return c.dependencyObservations(context.Background(), pod, model.ResourceRef{}, model.SourceRef{})
	}
	if obs := facts(nil); len(obs) > 0 {
		t.Errorf("got %+v", obs)
	}
	if obs := facts(map[string]string{"app": "db"}); len(obs) != 1 || obs[0].Payload["ready_endpoints"] != 0 {
		t.Errorf("got %+v", obs)
	}
}

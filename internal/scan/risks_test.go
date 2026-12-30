package scan

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
)

func rule(ops, groups, resources string) admissionv1.RuleWithOperations {
	r := admissionv1.RuleWithOperations{Rule: admissionv1.Rule{APIGroups: []string{groups}, APIVersions: []string{"*"}, Resources: []string{resources}}}
	for _, o := range strings.Split(ops, ",") {
		r.Operations = append(r.Operations, admissionv1.OperationType(o))
	}
	return r
}

// guard is a validating webhook on new pods, served by policy/hook.
func guard(change ...func(*admissionv1.ValidatingWebhook)) *admissionv1.ValidatingWebhookConfiguration {
	w := admissionv1.ValidatingWebhook{Name: "check.policy.example.com",
		ClientConfig: admissionv1.WebhookClientConfig{Service: &admissionv1.ServiceReference{Namespace: "policy", Name: "hook"}},
		Rules:        []admissionv1.RuleWithOperations{rule("CREATE,UPDATE", "", "pods")}}
	for _, c := range change {
		c(&w)
	}
	return &admissionv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: "policy-guard", CreationTimestamp: ago(48 * time.Hour)}, Webhooks: []admissionv1.ValidatingWebhook{w}}
}

func space(name string, labels map[string]string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
}

func hookService() *corev1.Service {
	return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "policy", Name: "hook"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "hook"}, Ports: []corev1.ServicePort{{Port: 443}}}}
}

func endpoints(ready bool) *corev1.Endpoints {
	set, at := corev1.EndpointSubset{}, []corev1.EndpointAddress{{IP: "10.0.0.9"}}
	if set.NotReadyAddresses = at; ready {
		set = corev1.EndpointSubset{Addresses: at}
	}
	return &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Namespace: "policy", Name: "hook"}, Subsets: []corev1.EndpointSubset{set}}
}

func hookPod(change ...func(*corev1.Pod)) *corev1.Pod {
	p := pod("hook-0", change...)
	p.Namespace, p.Labels = "policy", map[string]string{"app": "hook"}
	return p
}

func ca(t *testing.T, until time.Time) []byte {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: until.Add(-24 * time.Hour), NotAfter: until}
	der, err := x509.CreateCertificate(rand.Reader, c, c, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

var certGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}

func certs(t *testing.T, objs ...*unstructured.Unstructured) *dynfake.FakeDynamicClient {
	t.Helper()
	d := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{certGVR: "CertificateList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:   "GatewayList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}: "HTTPRouteList"})
	for _, u := range objs {
		if _, err := d.Resource(certGVR).Namespace(u.GetNamespace()).Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

// cert is valid for life. left is what remains, and renew is when cert-manager
// wants to renew it, counted from now. renew 0 means no plan.
func cert(name string, life, left, renew time.Duration, more map[string]any) *unstructured.Unstructured {
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	status := map[string]any{"notBefore": at(left - life), "notAfter": at(left), "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	if renew != 0 {
		status["renewalTime"] = at(renew)
	}
	for k, v := range more {
		status[k] = v
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "cert-manager.io/v1", "kind": "Certificate", "spec": map[string]any{"secretName": name + "-tls"}, "status": status,
		"metadata": map[string]any{"namespace": "prod", "name": name, "creationTimestamp": at(-400 * 24 * time.Hour)}}}
}

func risksOf(t *testing.T, opt Options, objs ...runtime.Object) *Result {
	t.Helper()
	opt.Now = now
	res, err := Run(context.Background(), fake.NewClientset(objs...), &verdicts{}, opt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestWebhookRisks(t *testing.T) {
	ignore := func(w *admissionv1.ValidatingWebhook) { p := admissionv1.Ignore; w.FailurePolicy = &p }
	bundle := func(d time.Duration) func(*admissionv1.ValidatingWebhook) {
		return func(w *admissionv1.ValidatingWebhook) { w.ClientConfig.CABundle = ca(t, now.Add(d)) }
	}
	rules := func(r ...admissionv1.RuleWithOperations) func(*admissionv1.ValidatingWebhook) {
		return func(w *admissionv1.ValidatingWebhook) { w.Rules = r }
	}
	only := func(ns string) func(*admissionv1.ValidatingWebhook) {
		return func(w *admissionv1.ValidatingWebhook) {
			w.NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": ns}}
		}
	}
	url := func(w *admissionv1.ValidatingWebhook) {
		u := "https://hooks.example.com"
		w.ClientConfig = admissionv1.WebhookClientConfig{URL: &u, CABundle: ca(t, now.Add(-time.Hour))}
	}
	external := hookService()
	external.Spec = corev1.ServiceSpec{Type: corev1.ServiceTypeExternalName, ExternalName: "hooks.example.com"}
	starting := func(p *corev1.Pod) {
		notReadySince(20 * time.Second)(p)
		p.CreationTimestamp = ago(20 * time.Second)
	}
	for name, tc := range map[string]struct {
		hook    *admissionv1.ValidatingWebhookConfiguration
		objs    []runtime.Object
		urgency Urgency // empty means no risk
		want    []string
		not     string
	}{
		"service is missing": {guard(), nil, Urgent, []string{"its Service policy/hook does not exist", "New pods", "CREATE, UPDATE of pods, in 2 of 2 namespaces"}, "own Service"},
		"pods crash": {guard(), []runtime.Object{hookService(), hookPod(crashing), endpoints(false)}, Urgent,
			[]string{"has no ready endpoints (pod hook-0: CrashLoopBackOff)", "matches the pods of its own Service"}, ""},
		"scaled to zero": {guard(), []runtime.Object{hookService()}, Urgent, []string{"no ready endpoints (it has no pods)"}, ""},
		"CA expired": {guard(bundle(-time.Hour)), []runtime.Object{hookService(), hookPod(), endpoints(true)}, Urgent,
			[]string{"the CA certificate in its configuration expired on 2026-10-01 11:00 UTC", "renew the certificate"}, ""},
		"not its own namespace": {guard(only("prod")), nil, Urgent, []string{"in 1 of 2 namespaces, namespaceSelector kubernetes.io/metadata.name=prod"}, "own Service"},
		"everything":            {guard(rules(rule("*", "*", "*/*"))), nil, Urgent, []string{"every operation of everything"}, ""},
		"node leases":           {guard(rules(rule("UPDATE", "coordination.k8s.io", "leases"))), []runtime.Object{space("kube-node-lease", nil)}, Urgent, []string{"signs of life of the nodes"}, "New pods"},
		"no pods matched":       {guard(rules(rule("CREATE", "example.com", "widgets"))), nil, Later, []string{"It stops no pods", "CREATE of widgets.example.com"}, ""},
		"only updates of pods":  {guard(rules(rule("UPDATE", "", "pods"))), nil, Later, []string{"It stops no pods"}, ""},
		"no such namespace":     {guard(only("gone")), nil, Later, []string{"in 0 of 2 namespaces"}, ""},
		"policy Ignore":         {guard(ignore), nil, Note, []string{"nothing is refused", "can wait up to 10 s"}, "are refused"},

		"healthy": {guard(bundle(time.Hour)), []runtime.Object{hookService(), hookPod(), endpoints(true)}, "", nil, ""},
		"one CA is left": {guard(func(w *admissionv1.ValidatingWebhook) {
			w.ClientConfig.CABundle = append(ca(t, now.Add(-time.Hour)), ca(t, now.Add(time.Hour))...)
		}), []runtime.Object{hookService(), hookPod(), endpoints(true)}, "", nil, ""},
		"url":               {guard(url), nil, "", nil, ""},
		"external name":     {guard(), []runtime.Object{external}, "", nil, ""},
		"pods are starting": {guard(), []runtime.Object{hookService(), hookPod(starting), endpoints(false)}, "", nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			res := risksOf(t, Options{}, append(tc.objs, tc.hook, pod("a"), space("prod", nil), space("policy", nil))[:]...)
			if tc.urgency == "" {
				if len(res.Risks) != 0 {
					t.Errorf("risks = %+v", res.Risks)
				}
				return
			}
			if len(res.Risks) != 1 || res.Risks[0].Urgency != tc.urgency {
				t.Fatalf("risks = %+v, want one that is %s", res.Risks, tc.urgency)
			}
			r := res.Risks[0]
			if r.Target.String() != "validatingwebhookconfiguration/policy-guard" || r.Webhook != "check.policy.example.com" || r.Who.Side != model.SideSetup {
				t.Errorf("risk = %+v", r)
			}
			all := r.Text + " " + r.Detail + " " + r.Next
			for _, w := range tc.want {
				if !strings.Contains(all, w) {
					t.Errorf("no %q in %s", w, all)
				}
			}
			if tc.not != "" && strings.Contains(all, tc.not) {
				t.Errorf("%q is wrong in %s", tc.not, all)
			}
			if strings.HasPrefix(r.Next, "delete") || !strings.Contains(r.Next, "Do not delete") {
				t.Errorf("next = %s", r.Next)
			}
		})
	}
}

func TestMutatingWebhookWithConditions(t *testing.T) {
	g := guard()
	m := &admissionv1.MutatingWebhookConfiguration{ObjectMeta: g.ObjectMeta, Webhooks: []admissionv1.MutatingWebhook{{Name: "inject.example.com", ClientConfig: g.Webhooks[0].ClientConfig, Rules: g.Webhooks[0].Rules,
		ObjectSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"inject": "yes"}}, MatchConditions: []admissionv1.MatchCondition{{Name: "not-system", Expression: "true"}}}}}
	r := risksOf(t, Options{}, m, pod("a"), space("policy", nil)).Risks
	if len(r) != 1 || r[0].Target.Kind != "mutatingwebhookconfiguration" || !strings.Contains(r[0].Detail, "objectSelector inject=yes, only when its matchConditions hold (not-system)") {
		t.Errorf("risks = %+v", r)
	}
	if strings.Contains(r[0].Detail, "own Service") {
		t.Error("nobody evaluated the condition, so nobody knows about its own pods")
	}
}

// A scan of one namespace is about that namespace.
func TestWebhooksOfOneNamespace(t *testing.T) {
	g := guard(func(w *admissionv1.ValidatingWebhook) {
		w.NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"guarded": "yes"}}
	})
	for ns, want := range map[string]int{"prod": 1, "dev": 0} {
		if res := risksOf(t, Options{Namespace: ns}, g, pod("a"), space("prod", map[string]string{"guarded": "yes"}), space("dev", nil)); len(res.Risks) != want {
			t.Errorf("%s: risks = %+v", ns, res.Risks)
		}
	}
}

func TestWebhooksThatMayNotBeRead(t *testing.T) {
	c := fake.NewClientset(pod("a"), guard())
	refuse(c, func(r, ns string) bool { return ns != "prod" })
	res, err := Run(context.Background(), c, &verdicts{}, Options{Now: now, Fallback: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, u := range res.Unchecked {
		if strings.Contains(u, "webhook") {
			n++
		}
	}
	if n != 1 || len(res.Risks) != 0 {
		t.Errorf("unchecked = %v, risks = %+v", res.Unchecked, res.Risks)
	}
}

const day = 24 * time.Hour

func TestCertificateRisks(t *testing.T) {
	ingress := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "shop"}, Spec: netv1.IngressSpec{TLS: []netv1.IngressTLS{{SecretName: "web-tls"}}}}
	failed := map[string]any{"failedIssuanceAttempts": int64(3), "conditions": []any{
		map[string]any{"type": "Ready", "status": "True"}, map[string]any{"type": "Issuing", "status": "False", "message": "the issuer said no"}}}
	for name, tc := range map[string]struct {
		cert    *unstructured.Unstructured
		percent int
		urgency Urgency
		want    []string
	}{
		"renewal is late":      {cert("web", 90*day, 20*day, -10*day, nil), 0, Later, []string{"expires on 2026-10-21 12:00 UTC, in 20 days, and its renewal is 10 days late", "Used by ingress/prod/shop"}},
		"little is left":       {cert("web", 90*day, 5*day, -25*day, failed), 0, Urgent, []string{"3 attempt(s) to renew it failed", "the issuer said no"}},
		"nobody plans it":      {cert("web", 365*day, 20*day, 0, nil), 0, Urgent, []string{"no renewal is planned"}},
		"a day, late":          {cert("web", day, 5*time.Hour, -3*time.Hour, nil), 0, Later, []string{"in 5 hours"}},
		"expired and unused":   {cert("api", 90*day, -day, -31*day, nil), 0, Urgent, []string{"Certificate api expired on 2026-09-30 12:00 UTC", "No Ingress or Gateway"}},
		"more percent":         {cert("web", 100*day, 20*day, -10*day, nil), 30, Urgent, nil},
		"plenty left":          {cert("web", 90*day, 80*day, 50*day, nil), 0, "", nil},
		"a day, normal":        {cert("web", day, 9*time.Hour, time.Hour, nil), 0, "", nil},
		"short but planned":    {cert("web", 90*day, 2*day, day, nil), 0, "", nil}, // renewBefore can be short
		"being renewed":        {cert("web", 90*day, 30*day, -5*time.Minute, nil), 0, "", nil},
		"being renewed, a day": {cert("web", day, 8*time.Hour, -5*time.Minute, nil), 0, "", nil},
		"no plan, plenty left": {cert("web", 365*day, 100*day, 0, nil), 0, "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			res := risksOf(t, Options{Dynamic: certs(t, tc.cert), CertPercent: tc.percent}, ingress, pod("a"))
			if tc.urgency == "" {
				if len(res.Risks) != 0 {
					t.Errorf("risks = %+v", res.Risks)
				}
				return
			}
			if len(res.Risks) != 1 || res.Risks[0].Urgency != tc.urgency {
				t.Fatalf("risks = %+v, want one that is %s", res.Risks, tc.urgency)
			}
			for _, w := range tc.want {
				if all := res.Risks[0].Text + " " + res.Risks[0].Detail; !strings.Contains(all, w) {
					t.Errorf("no %q in %s", w, all)
				}
			}
		})
	}
}

// One that a route uses is broken, so it is not a risk as well.
func TestExpiredCertificateIsReportedOnce(t *testing.T) {
	ingress := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "shop"}, Spec: netv1.IngressSpec{TLS: []netv1.IngressTLS{{SecretName: "web-tls"}}}}
	res := risksOf(t, Options{Dynamic: certs(t, cert("web", 90*day, -day, -31*day, nil))}, ingress, pod("a"))
	if len(res.Items) != 1 || len(res.Risks) != 0 {
		t.Errorf("items = %+v\nrisks = %+v", res.Items, res.Risks)
	}
}

func TestRisksStayApart(t *testing.T) {
	plain := func(s string) string { return s }
	res := risksOf(t, Options{}, guard(), pod("a"), space("prod", nil), space("policy", nil))
	var text, md bytes.Buffer
	res.Text(&text)
	res.Markdown(&md, plain)
	for out, wants := range map[string][]string{
		text.String(): {"nothing is broken (1 pods checked)\n\n1 risk, apart from what is broken:\n\n  [high] validatingwebhookconfiguration/policy-guard\n", "who acts: ", "next: repair service/policy/hook first", "check: kubectl get endpointslices", "\n\na scan never checks: "},
		md.String():   {"Nothing is broken (1 pods checked).\n\n### 1 risk, apart from what is broken\n", "| high | validatingwebhookconfiguration/policy-guard |"},
	} {
		for _, w := range wants {
			if !strings.Contains(out, w) {
				t.Errorf("no %q in\n%s", w, out)
			}
		}
	}
	if b, _ := json.Marshal(res); !strings.Contains(string(b), `"items":[]`) || !strings.Contains(string(b), `"urgency":"high"`) {
		t.Errorf("json = %s", b)
	}
	if b, _ := json.Marshal(risksOf(t, Options{}, pod("a"))); !strings.Contains(string(b), `"risks":[]`) {
		t.Errorf("json = %s", b)
	}
	if !res.WorthPosting() {
		t.Error("a chat should hear about an urgent risk")
	}
	if (&Result{Risks: []Risk{{Urgency: Note}}}).WorthPosting() {
		t.Error("a note is no reason to post")
	}
}

func TestKnownRisksAreNotRepeated(t *testing.T) {
	st := &State{Seen: map[string]time.Time{}}
	objs := []runtime.Object{guard(), pod("a"), space("prod", nil)}
	if first := risksOf(t, Options{State: st}, objs...); len(first.Risks) != 1 || first.KnownRisks != 0 {
		t.Fatalf("first = %+v", first)
	}
	second := risksOf(t, Options{State: st}, objs...)
	if len(second.Risks) != 0 || second.KnownRisks != 1 || second.Known != 0 || second.WorthPosting() {
		t.Errorf("second = %+v", second)
	}
	var text bytes.Buffer
	second.Text(&text)
	if !strings.Contains(text.String(), "nothing is broken (1 pods checked)\n\n1 known risk(s) not shown\n") {
		t.Errorf("text = %s", &text)
	}
}

func TestRiskCountsWhatItStops(t *testing.T) {
	r := &Result{Items: []Item{{Cause: "Pods of deployment/prod/api cannot be created: the admission webhook a.example.com does not answer: x"}, {Cause: "the admission webhook b.example.com denied the pod"}}}
	r.addRisks([]Risk{{Webhook: "a.example.com"}, {Webhook: "b.example.com"}}, Options{})
	if r.Risks[0].Blocks != 1 || r.Risks[1].Blocks != 0 {
		t.Errorf("risks = %+v", r.Risks)
	}
}

// The list of what no scan checks does not name Flux and Argo CD any more, so a
// refusal must be visible.
func TestRefusedUpdatesAreNamed(t *testing.T) {
	w := newWorld(t, []runtime.Object{pod("a")})
	refuse(w.dyn, func(r, _ string) bool { return r == "kustomizations" || r == "applications" })
	res := w.scan(t, &verdicts{}, Options{})
	for _, want := range []string{"kustomizations.kustomize.toolkit.fluxcd.io", "applications.argoproj.io"} {
		if n := strings.Count(strings.Join(res.Unchecked, " "), want); n != 1 {
			t.Errorf("%s stands there %d times: %v", want, n, res.Unchecked)
		}
	}
}

// An update that the same webhook stops counts, and the cause behind the Service is
// named only when it is in the list.
func TestWebhookBehindAnUpdate(t *testing.T) {
	refused := kustomization("api", "ReconciliationFailed", `Deployment/prod/api dry-run failed: failed calling webhook "check.policy.example.com": no endpoints available`)
	w := newWorld(t, []runtime.Object{guard(), hookService(), space("policy", nil), hookPod(crashing)}, refused)
	res := w.scan(t, &verdicts{}, Options{})
	if len(res.Risks) != 1 || res.Risks[0].SameAs != "pod/policy/hook-0" {
		t.Fatalf("%+v", res.Risks)
	}
	if !strings.Contains(textOf(res), "next: repair pod/policy/hook-0 first, which is in the list above") {
		t.Error(textOf(res))
	}
}

package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/pkg/api"
)

const hookDown = `Internal error occurred: failed calling webhook "check.policy.example.com": failed to call webhook: Post "https://hook.policy.svc:443/validate?timeout=10s": no endpoints available for service "hook"`

func policyHook(name string) *admissionv1.ValidatingWebhookConfiguration {
	return &admissionv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: "policy-guard", CreationTimestamp: ago(48 * time.Hour)},
		Webhooks: []admissionv1.ValidatingWebhook{{Name: name,
			ClientConfig: admissionv1.WebhookClientConfig{CABundle: []byte("-----BEGIN CERTIFICATE-----\nbm90IG9uZQ==\n-----END CERTIFICATE-----\n"), Service: &admissionv1.ServiceReference{Namespace: "policy", Name: "hook"}},
			Rules: []admissionv1.RuleWithOperations{{Operations: []admissionv1.OperationType{"CREATE"}, Rule: admissionv1.Rule{APIGroups: []string{""}, APIVersions: []string{"v1"}, Resources: []string{"pods"}}},
				{Operations: []admissionv1.OperationType{"CREATE"}, Rule: admissionv1.Rule{APIGroups: []string{"acme.example.com"}, APIVersions: []string{"v1"}, Resources: []string{"widgets"}}}},
			NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"acme": "secret-team"}}}}}
}

func policyObjects() []runtime.Object {
	bad := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "hook-0", Namespace: "policy", Labels: map[string]string{"app": "hook"}, CreationTimestamp: ago(time.Hour)},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "hook", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}}}
	return []runtime.Object{blockedDeployment(hookDown), bad,
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: "policy"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "hook"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod", Labels: map[string]string{"acme": "secret-team"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "policy"}}}
}

func TestDiagnoseWebhookBehindRefusedPods(t *testing.T) {
	res := diagnose(t, fake.NewSimpleClientset(append(policyObjects(), policyHook("check.policy.example.com"))...), "deployment", "api")
	wantTop(t, res, model.CatCreateBlocked, "the admission webhook check.policy.example.com does not answer: its Service policy/hook has no ready endpoints (pod hook-0: CrashLoopBackOff)")
	wantWho(t, res.Who, model.SideSetup, "Whoever runs the webhook has to repair it")
	if a := advice(t, res); !strings.HasPrefix(a, "repair service/policy/hook first") {
		t.Errorf("advice = %s", a)
	}
	ev, _ := json.Marshal(res.Evidence)
	labels := string(ev)
	for _, w := range []string{"is in validatingwebhookconfiguration/policy-guard", "namespaceSelector acme=secret-team", "in 1 of 2 namespaces"} {
		if !strings.Contains(labels, w) {
			t.Errorf("no %q in\n%s", w, labels)
		}
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "BEGIN CERTIFICATE") || strings.Contains(string(b), "bm90IG9uZQ") {
		t.Error("the caBundle was recorded")
	}
	// Nothing of the configuration leaves with a sanitized record.
	inc := &model.Incident{}
	b, _ := json.Marshal(res.Observations) // as a record on disk
	if err := json.Unmarshal(b, &inc.Observations); err != nil {
		t.Fatal(err)
	}
	out, _ := redact.New(redact.Options{}).Incident(inc)
	b, _ = json.Marshal(out.Observations)
	for _, secret := range []string{"secret-team", "policy-guard", "acme.example.com", "check.policy", `"hook"`} {
		if strings.Contains(string(b), secret) {
			i := strings.Index(string(b), secret)
			t.Errorf("%s is still there: %s", secret, b[max(0, i-200):i+60])
		}
	}
}

func TestDiagnoseWebhookThatIsNotToBlame(t *testing.T) {
	// Another webhook with a broken Service, and the one that is named is gone.
	res := diagnose(t, fake.NewSimpleClientset(append(policyObjects(), policyHook("other.example.com"))...), "deployment", "api")
	wantTop(t, res, model.CatCreateBlocked, "check.policy.example.com does not answer: its Service policy/hook had no ready endpoints")
	for _, o := range res.Observations {
		if o.Kind == "webhook.state" {
			t.Errorf("unrelated webhook: %+v", o)
		}
	}
	// A quota is a quota, whatever the webhooks do.
	objs := append(policyObjects()[1:], blockedDeployment(quotaMsg), policyHook("check.policy.example.com"))
	wantTop(t, diagnose(t, fake.NewSimpleClientset(objs...), "deployment", "api"), model.CatCreateBlocked, "the quota compute is used up")
}

func TestDiagnoseWebhookWithoutTheRight(t *testing.T) {
	c := fake.NewSimpleClientset(append(policyObjects(), policyHook("check.policy.example.com"))...)
	refuse(c, func(_, resource, _ string) bool { return strings.HasSuffix(resource, "webhookconfigurations") })
	res := diagnoseWith(t, c, extensions{}, "deployment", "api")
	wantTop(t, res, model.CatCreateBlocked, "its Service policy/hook had no ready endpoints")
	n := 0
	for _, g := range res.EvidenceGaps {
		if strings.Contains(g.Expected+g.Description, "webhook") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("gaps = %+v", res.EvidenceGaps)
	}
}

func certificateWith(until, renew time.Duration, more ...any) runtime.Object {
	at := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
	status := map[string]any{"notBefore": at(until - 90*24*time.Hour), "notAfter": at(until), "renewalTime": at(renew), "conditions": append([]any{cond("Ready", "True", "Ready", "")}, more...)}
	return object("cert-manager.io/v1", "Certificate", "web", map[string]any{"secretName": "web-tls"}, status)
}

func investigateCert(t *testing.T, c *fake.Clientset, cert runtime.Object, kind, name string) *api.InvestigationResult {
	t.Helper()
	return diagnoseWith(t, c, extensions{objects: []runtime.Object{cert}}, kind, name)
}

func TestDiagnoseCertificate(t *testing.T) {
	const day = 24 * time.Hour
	ingress := &netv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "shop", CreationTimestamp: ago(time.Hour)}, Spec: netv1.IngressSpec{TLS: []netv1.IngressTLS{{SecretName: "web-tls"}}}}
	late := certificateWith(20*day+time.Hour, -10*day-time.Hour, cond("Issuing", "False", "Failed", "the issuer said no"))
	res := investigateCert(t, fake.NewSimpleClientset(ingress), late, "certificate", "web")
	wantTop(t, res, model.CatCertificate, "in 20 days, and its renewal is 10 days late")
	if res.Incident.Severity != model.SevWarning {
		t.Errorf("severity = %s", res.Incident.Severity)
	}
	if a := advice(t, res); !strings.Contains(a, "does not renew Certificate web") {
		t.Errorf("advice = %s", a)
	}
	wantShort(t, res, "used by ingress/prod/shop", "CHECK: kubectl get certificates.cert-manager.io web -n prod")
	wantWho(t, res.Who, model.SideUnclear, "")

	res = investigateCert(t, fake.NewSimpleClientset(), certificateWith(-day, -31*day), "certificate", "web")
	wantTop(t, res, model.CatCertificate, "Certificate web expired on")

	if res := investigateCert(t, fake.NewSimpleClientset(), certificateWith(60*day, 30*day), "certificate", "web"); len(res.Hypotheses) != 0 {
		t.Errorf("healthy: %+v", res.Hypotheses)
	}
	// It still works, so it is no cause for the Ingress.
	if res := investigateCert(t, fake.NewSimpleClientset(ingress), late, "ingress", "shop"); topHypothesis(res) != nil && topHypothesis(res).Category == model.CatCertificate {
		t.Errorf("ingress: %+v", topHypothesis(res))
	}
	if res := investigateCert(t, fake.NewSimpleClientset(), late, "certificate", "wbe"); res.Incident.Status != model.StatusNoData {
		t.Errorf("typo: %+v", res.Incident)
	}
}

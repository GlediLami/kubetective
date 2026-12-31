package cli

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
)

// The fifth blind test, by version 1.8.0. The names here are others than in the test.

const calling = `Internal error occurred: failed calling webhook "check.policy.example.com": failed to call webhook: Post "https://hook.policy.svc:443/validate?timeout=10s": `

// refusedAt is the message of a FailedCreate event of the ReplicaSet, some time ago.
func refusedAt(name, msg string, d time.Duration) *corev1.Event {
	e := eventOn("ReplicaSet", "api-6d5f7c9b8", "FailedCreate", `Error creating: `+msg)
	e.Name, e.LastTimestamp = name, ago(d)
	return e
}

// hookThatRuns is a webhook with ready pods, and a Deployment that failed first with msg.
func hookThatRuns(msg string, since time.Duration, events ...runtime.Object) []runtime.Object {
	dep := blockedDeployment(msg)
	dep.Status.Conditions[0].LastUpdateTime = ago(since)
	dep.Status.Conditions[0].LastTransitionTime = ago(since)
	yes := true
	objs := []runtime.Object{dep, policyHook("check.policy.example.com"),
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "api-6d5f7c9b8", Namespace: "prod", UID: "rs-api", CreationTimestamp: ago(10 * time.Minute),
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "api", UID: "d-api", Controller: &yes}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "hook-0", Namespace: "policy", Labels: map[string]string{"app": "hook"}, CreationTimestamp: ago(time.Hour)},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
				ContainerStatuses: []corev1.ContainerStatus{{Name: "hook", Ready: true, State: running(true, time.Hour)}}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: "policy"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "hook"}}},
		&corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: "policy"}, Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.0.0.9"}}}}}}
	return append(objs, events...)
}

func TestNewestAnswerOfAWebhookWins(t *testing.T) {
	const refusal = calling + "dial tcp 10.96.30.95:443: connect: connection refused"
	const unknown = calling + "tls: failed to verify certificate: x509: certificate signed by unknown authority"
	const guard = "validatingwebhookconfiguration/policy-guard"
	for name, c := range map[string]struct {
		first  string
		events []runtime.Object
		claim  string
		step   []string
		not    string
	}{
		"a certificate of another CA": {refusal, []runtime.Object{refusedAt("a", refusal, 9*time.Minute), refusedAt("b", unknown, time.Minute)},
			"does not trust the certificate of its Service policy/hook, because the caBundle in " + guard + " does not fit it", []string{"caBundle", guard}, "refused the connection"},
		"expired": {refusal, []runtime.Object{refusedAt("b", calling+"tls: failed to verify certificate: x509: certificate has expired or is not yet valid: current time 2026-10-01T12:00:00Z is after 2026-09-01T00:00:00Z", time.Minute)},
			"the certificate of its Service policy/hook expired", []string{"renew the certificate", guard}, "refused the connection"},
		"not valid yet": {refusal, []runtime.Object{refusedAt("b", calling+"x509: certificate has expired or is not yet valid: current time 2026-10-01T12:00:00Z is before 2026-11-01T00:00:00Z", time.Minute)},
			"the certificate of its Service policy/hook is not valid yet", []string{"certificate", guard}, "expired"},
		"another host name": {refusal, []runtime.Object{refusedAt("b", calling+"tls: failed to verify certificate: x509: certificate is valid for hook, hook.other.svc, not hook.policy.svc", time.Minute)},
			"the certificate of its Service policy/hook is not made for the name hook.policy.svc", []string{"hook.policy.svc", "certificate"}, "refused the connection"},
		"refused then and now": {refusal, []runtime.Object{refusedAt("a", refusal, time.Minute)},
			"its Service policy/hook refused the connection", []string{"repair service/policy/hook first"}, "certificate"},
		"an old certificate error": {unknown, []runtime.Object{refusedAt("a", unknown, 9*time.Minute), refusedAt("b", refusal, time.Minute)},
			"its Service policy/hook refused the connection", []string{"repair service/policy/hook first"}, "certificate"},
		"it answers now and says no": {refusal, []runtime.Object{refusedAt("b", `admission webhook "check.policy.example.com" denied the request: no latest tag`, time.Minute)},
			"the admission webhook check.policy.example.com denied the pod", []string{"change what the admission webhook"}, "does not answer"},
		"an event from before the condition": {unknown, []runtime.Object{refusedAt("a", refusal, 30*time.Minute)},
			"does not trust the certificate", []string{"caBundle"}, "refused the connection"},
		"another webhook": {refusal, []runtime.Object{refusedAt("b", strings.Replace(unknown, "check.policy", "other.policy", 1), time.Minute)},
			"check.policy.example.com does not answer: its Service policy/hook refused the connection", []string{"repair service/policy/hook first"}, "certificate"},
		"no TLS at all": {refusal, []runtime.Object{refusedAt("b", calling+"tls: first record does not look like a TLS handshake", time.Minute)},
			"the TLS connection to its Service policy/hook fails", []string{"repair service/policy/hook first"}, "does not trust"},
	} {
		t.Run(name, func(t *testing.T) {
			since := 9 * time.Minute
			res := diagnose(t, fake.NewSimpleClientset(hookThatRuns(c.first, since, c.events...)...), "deployment", "api")
			wantTop(t, res, model.CatCreateBlocked, c.claim)
			wantWho(t, res.Who, model.SideSetup, "")
			if top := topHypothesis(res); strings.Contains(top.Claim, c.not) {
				t.Errorf("claim = %s", top.Claim)
			}
			for _, s := range c.step {
				if a := advice(t, res); !strings.Contains(a, s) {
					t.Errorf("no %q in: %s", s, a)
				}
			}
		})
	}
}

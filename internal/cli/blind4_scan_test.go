package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// The incidents 02, 08 and 09 of the second blind test of v1.7 with the real engine,
// see hack/live/blind/fourth.
func TestScanAfterTheSecondBlindTest(t *testing.T) {
	text := func(objs []runtime.Object, message string) string {
		release := customObj("helm.toolkit.fluxcd.io/v2", "HelmRelease", "newsletter", "newsletter", map[string]any{
			"spec":   map[string]any{"interval": "30m"},
			"status": map[string]any{"conditions": []any{condAgo("Ready", "False", "UpgradeFailed", message, 2*time.Minute)}}})
		members := customObj("messaging.acme.example/v1", "Broker", "crm", "members", map[string]any{"status": map[string]any{"state": "error", "conditions": []any{
			condAgo("ready", "True", "", "", time.Hour), condAgo("error", "True", "ErrorReconcile", "volume of members-mysql cannot shrink from 20Gi to 10Gi, reconcile stopped", 12*time.Minute)}}})
		sessions := customObj("messaging.acme.example/v1", "Broker", "crm", "sessions", map[string]any{"status": map[string]any{"state": "ready", "conditions": []any{
			condAgo("initializing", "True", "", "", time.Hour), condAgo("ready", "True", "", "", 50*time.Minute)}}})
		var b bytes.Buffer
		scanAll(t, objs, release, members, sessions).Text(&b)
		t.Logf("\n%s", &b)
		return b.String()
	}
	objs := failedJob("reindex", "", corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1})
	j := objs[0].(*batchv1.Job)
	j.OwnerReferences, j.Status = nil, batchv1.JobStatus{Failed: 1, Succeeded: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue}, {Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}

	out := text(objs, `Helm upgrade failed for release newsletter/newsletter with chart podinfo@6.16.0: server-side apply failed for object newsletter/newsletter-podinfo /v1, Kind=Service: Service "newsletter-podinfo" is invalid: spec.type: Unsupported value: "loadbalancer": supported values: "ClusterIP", "ExternalName", "LoadBalancer", "NodePort"`)
	for _, want := range []string{
		"broker/crm/members is not ready (ErrorReconcile): volume of members-mysql cannot shrink from 20Gi to 10Gi",
		`spec.type: Unsupported value: "loadbalancer"`,
		`next: fix spec.type of service/newsletter/newsletter-podinfo. The API server does not accept "loadbalancer"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q", want)
		}
	}
	for _, no := range []string{"reindex", "sessions"} {
		if strings.Contains(out, no) {
			t.Errorf("%s is healthy, and the scan names it", no)
		}
	}
	// A message without a field gets no invented one.
	if out := text(nil, `Helm upgrade failed for release newsletter/newsletter with chart podinfo@6.16.0: Service "x" is invalid`); !strings.Contains(out, "fix the field of the object that the message names") {
		t.Error("the step names something that the message does not")
	}
}

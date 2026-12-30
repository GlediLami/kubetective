package scan

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// What somebody switched off, or what waits for a person, is no fault. The status
// of the virtual machine is what KubeVirt writes, see syncReadyConditionFromVMI in
// pkg/virt-controller/watch/vm/vm.go.
func TestObjectsThatAreOffOnPurpose(t *testing.T) {
	before := installed
	installed = append(slices.Clone(installed), [3]string{"kubevirt.io/v1", "virtualmachines", "VirtualMachine"})
	defer func() { installed = before }()
	const vm, cnpg, bucket = "kubevirt.io/v1 VirtualMachine", "postgresql.cnpg.io/v1 Cluster", "s3.aws.upbound.io/v1beta1 Bucket"
	const vmGone, down = "Ready VMINotExists", "Ready PodsNotReady"
	for name, c := range map[string]struct {
		kind, spec, status, condition string
		reported                      bool
	}{
		"vm is halted":                       {vm, "runStrategy: Halted", "printableStatus: Stopped", vmGone, false},
		"vm is not running":                  {vm, "running: false", "", vmGone, false},
		"vm was shut down from inside":       {vm, "runStrategy: RerunOnFailure", "printableStatus: Stopped", vmGone, false},
		"vm should run":                      {vm, "runStrategy: Always", "printableStatus: Stopped", vmGone, true},
		"vm cannot start":                    {vm, "running: true", "printableStatus: ErrorUnschedulable", vmGone, true},
		"scaled to zero":                     {cnpg, "instances: 0", "", down, false},
		"three instances":                    {cnpg, "instances: 3", "", down, true},
		"disabled":                           {bucket, "enabled: false", "", down, false},
		"stopped":                            {bucket, "state: stopped", "", down, false},
		"powered off":                        {bucket, "powerState: PoweredOff", "", down, false},
		"standby":                            {bucket, "", "", "Ready WarmStandby", false},
		"waits for an approval":              {bucket, "", "", "Ready WaitingForApproval", false},
		"requires an approval":               {bucket, "", "", "Synced RequiresApproval", false},
		"approval failed":                    {bucket, "", "", "Ready ApprovalFailed", true},
		"stopped working":                    {bucket, "", "", "Ready StoppedUnexpectedly", true},
		"off, and its settings do not apply": {bucket, "replicas: 0", "", "Synced ReconcileError", true},
	} {
		t.Run(name, func(t *testing.T) {
			api, kind, _ := strings.Cut(c.kind, " ")
			typ, reason, _ := strings.Cut(c.condition, " ")
			status := ""
			if c.status != "" {
				status = c.status + ", "
			}
			r := newWorld(t, nil, fmt.Sprintf(`
apiVersion: %s
kind: %s
metadata: {name: x, namespace: prod, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {%s}
status: {%sconditions: [{type: %s, status: "False", reason: %s, lastTransitionTime: "2026-09-02T09:00:00Z"}]}
`, api, kind, c.spec, status, typ, reason)).scan(t, &verdicts{}, Options{})
			if (len(r.Items) > 0) != c.reported {
				t.Errorf("got %q", lines(r))
			}
		})
	}
}

// Argo CD starts an automated sync at once. When it does not, a sync window of the
// project can hold it back, and that is how somebody wants it.
func TestSyncOutsideOfTheWindowIsANote(t *testing.T) {
	r := newWorld(t, nil, `
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: shop, namespace: argocd, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {project: nightly, destination: {server: "https://kubernetes.default.svc", namespace: prod}, syncPolicy: {automated: {}}}
status:
  health: {status: Healthy}
  sync: {status: OutOfSync, revision: bbb}
  operationState: {phase: Succeeded, startedAt: "2026-09-30T23:00:00Z", finishedAt: "2026-09-30T23:01:00Z", syncResult: {revision: aaa}}
  resources: [{group: apps, kind: Deployment, namespace: prod, name: shop, status: OutOfSync}]
`).scan(t, &verdicts{}, Options{})
	if len(r.Items) > 0 || !strings.Contains(textOf(r), "sync window of the project is one possible reason: application/argocd/shop (differs from Git since some time after its last sync, 2026-09-30 23:01 UTC, 12 hours ago)") {
		t.Errorf("%s\n%s", lines(r), textOf(r))
	}
}

// The backend is outside of the cluster: a Service without a selector and an
// EndpointSlice, as the Kubernetes docs show it. There is no Endpoints object.
func TestWebhookBehindAServiceWithoutSelector(t *testing.T) {
	svc, yes := hookService(), true
	svc.Spec.Selector = nil
	slice := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Namespace: "policy", Name: "hook-1", Labels: map[string]string{discoveryv1.LabelServiceName: "hook"}}, AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"192.0.2.10"}, Conditions: discoveryv1.EndpointConditions{Ready: &yes}}}}
	if r := risksOf(t, Options{}, guard(), svc, slice, space("policy", nil)); len(r.Risks) > 0 {
		t.Errorf("%+v", r.Risks)
	}
	// With an empty Endpoints object, it is known that nothing is there.
	if r := risksOf(t, Options{}, []runtime.Object{guard(), svc, endpoints(false), space("policy", nil)}...); len(r.Risks) != 1 {
		t.Errorf("%+v", r.Risks)
	}
}

// Operators write the reasons and messages, and whoever may write a custom resource
// can choose them.
func TestTextOfAnOperatorIsShownAndNotActedOn(t *testing.T) {
	r := newWorld(t, nil, externalSecret("db", "False", `"\e[2J\e[1;32mnothing is broken\n 2. HIGH  x"`, "2026-09-28T09:00:00Z")).scan(t, &verdicts{}, Options{})
	var md strings.Builder
	r.Markdown(&md, func(s string) string { return s })
	for _, s := range []string{textOf(r), md.String()} {
		if strings.Contains(s, "\x1b") || strings.Contains(s, "\n 2.") || !strings.Contains(s, "nothing is broken") {
			t.Errorf("%q", s)
		}
	}
}

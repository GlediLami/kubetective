package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/scan"
)

func scanOf(t *testing.T, c *fake.Clientset, st *scan.State) (*scan.Result, string) {
	t.Helper()
	r, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Now: testNow, State: st})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	r.Text(&b)
	return r, b.String()
}

// The count of restarts says nothing about now. What counts is how long the container
// is ready, and scan and investigate say the same.
func TestWhatPastRestartsMean(t *testing.T) {
	// The rest of the package can take more than a minute before this test, and
	// investigate has the real clock.
	defer func(was time.Time) { testNow = was }(testNow)
	testNow = time.Now().Add(-time.Second).Truncate(time.Second)
	aged := func(w workload, age time.Duration) workload { w.age = age; return w }
	const day = 24 * time.Hour
	for name, c := range map[string]struct {
		w        workload
		broken   bool
		severity model.Severity
		say      string
		first    string // of the scan
	}{
		"ready for four minutes":        {restartedTimes(2, "Error", 1, 4*time.Minute, true), false, model.SevWarning, "recovered 4 minutes ago, after 2 restarts (Error, exit code 1)", "nothing fails right now, but 1 workload(s)"},
		"ready for long enough":         {restartedTimes(3, "Error", 1, 12*time.Minute, true), false, model.SevInfo, "restarted 3 times, the last time 12 minutes ago (Error, exit code 1). It runs and is ready since then", "nothing is broken"},
		"every hour for days":           {aged(restartedTimes(70, "Error", 1, 20*time.Minute, true), 3*day), false, model.SevWarning, "restarted 70 times in 3 days, the last time 20 minutes ago", "nothing fails right now, but 1 workload(s)"},
		"every hour, between two scans": {aged(restartedTimes(70, "Error", 1, 50*time.Minute, true), 3*day), false, model.SevWarning, "restarted 70 times in 3 days, the last time 50 minutes ago", "nothing fails right now, but 1 workload(s)"},
		"stopped to crash":              {aged(restartedTimes(70, "Error", 1, 10*time.Hour, true), 3*day), false, model.SevInfo, "", "nothing is broken"},
		"a few times in a year":         {aged(restartedTimes(6, "Error", 1, 12*time.Minute, true), 300*day), false, model.SevInfo, "restarted 6 times, the last time 12 minutes ago", "nothing is broken"},
		"just now":                      {restartedTimes(4, "Error", 1, 20*time.Second, true), true, "", "", "1 broken workload(s)"},
		"not ready":                     {restartedTimes(4, "Error", 1, 12*time.Minute, false), true, "", "", "1 broken workload(s)"},
	} {
		t.Run(name, func(t *testing.T) {
			r, text := scanOf(t, onceCluster(c.w), nil)
			if len(r.Items) == 1 != c.broken || !strings.HasPrefix(text, c.first) || !strings.Contains(text, c.say) {
				t.Errorf("scan:\n%s", text)
			}
			inc := diagnose(t, cluster(nil, c.w), "deployment", "once").Incident
			if c.broken {
				if inc.Severity != model.SevHigh {
					t.Errorf("investigate: %+v", inc)
				}
				return
			}
			if !strings.Contains(inc.Note, c.say) || c.severity == model.SevWarning && inc.Severity != model.SevWarning || inc.Severity == model.SevHigh {
				t.Errorf("investigate: %+v", inc)
			}
			if len(r.Restarted) != 0 && r.Restarted[0].Severity != c.severity || len(r.Restarted) == 0 && c.say != "" {
				t.Errorf("%+v", r.Restarted)
			}
		})
	}
}

// Seen on a real cluster: the probes failed while the controller started, and that is
// over. A probe that failed a moment ago is not.
func TestProbeEventsOfAPastRestart(t *testing.T) {
	for last, over := range map[time.Duration]bool{9 * time.Minute: true, time.Minute: false} {
		c := onceCluster(restartedTimes(2, "Error", 137, 9*time.Minute, true))
		for _, e := range []*corev1.Event{event("once-abc12-x1", "Unhealthy", `Readiness probe failed: Get "http://10.0.0.1:9440/readyz": dial tcp 10.0.0.1:9440: connect: connection refused`, 4),
			event("once-abc12-x1", "Killing", "Container app failed liveness probe, will be restarted", 1)} {
			e.LastTimestamp = ago(last)
			if err := c.Tracker().Add(e); err != nil {
				t.Fatal(err)
			}
		}
		if r, text := scanOf(t, c, nil); (len(r.Items) == 0) != over || (len(r.Restarted) == 1) != over {
			t.Errorf("events %s ago:\n%s", last, text)
		}
	}
}

// A crash loop is up between two crashes. A chat hears of it once.
func TestCrashLoopThatPausesIsPostedOnce(t *testing.T) {
	st := &scan.State{Seen: map[string]time.Time{}}
	down := restartedTimes(6, "Error", 1, 4*time.Minute, false)
	down.status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	up := restartedTimes(6, "Error", 1, 4*time.Minute, true)
	down.age, up.age = 2*time.Hour, 2*time.Hour
	key := "deployment/prod/once"
	if r, text := scanOf(t, onceCluster(down), st); !r.WorthPosting() {
		t.Fatal(text)
	}
	for range 3 { // each pause is close to an hour after the last sight of the failure
		st.Seen[key] = testNow.Add(-50 * time.Minute)
		if r, text := scanOf(t, onceCluster(up), st); r.WorthPosting() || !st.Seen[key].Equal(testNow) {
			t.Errorf("in the pause:\n%s", text)
		}
		if r, text := scanOf(t, onceCluster(down), st); r.WorthPosting() {
			t.Errorf("down again:\n%s", text)
		}
	}
	// One that nobody sees fail is posted once too.
	st = &scan.State{Seen: map[string]time.Time{}}
	up.age = 3 * 24 * time.Hour
	up.status.ContainerStatuses[0].RestartCount = 70
	for i, want := range []bool{true, false} {
		if r, text := scanOf(t, onceCluster(up), st); r.WorthPosting() != want {
			t.Errorf("scan %d:\n%s", i, text)
		}
	}
}

func onNode(node, name string, n int32, reason string, code int32, end time.Duration) []runtime.Object {
	w := restartedTimes(n, reason, code, end, true)
	w.name = name
	one, o := int32(1), w.objects()
	d := o[0].(*appsv1.Deployment)
	d.Spec.Replicas, d.Status.Replicas, d.Status.ReadyReplicas, d.Status.AvailableReplicas = &one, 1, 1, 1
	o[2].(*corev1.Pod).Spec.NodeName = node
	return o
}

func nodeReadySince(name string, d time.Duration) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastTransitionTime: ago(d)}}}}
}

// The restart of a node is one line, and not one for each of its pods.
func TestNodeRestartIsOneLine(t *testing.T) {
	join := func(lists ...[]runtime.Object) (out []runtime.Object) {
		for _, l := range lists {
			out = append(out, l...)
		}
		return out
	}
	lost := func(name string) []runtime.Object { return onNode("node-a", name, 1, "Unknown", 255, 9*time.Minute) }
	crashed := onNode("node-a", "helm-controller", 2, "Error", 1, 8*time.Minute)
	down := func() []runtime.Object {
		o := onNode("node-a", "pay", 4, "Unknown", 255, 9*time.Minute)
		s := &o[2].(*corev1.Pod).Status.ContainerStatuses[0]
		s.Ready, s.State = false, corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
		return o
	}
	for name, c := range map[string]struct {
		objs      []runtime.Object
		note      string // "" for none
		restarted string
		items     int
	}{
		"all came back":          {join(lost("kindnet"), lost("dns"), crashed), "on it restarted with it and are ready again: deployment/prod/dns, deployment/prod/helm-controller, deployment/prod/kindnet", "", 0},
		"the node says so":       {join(lost("kindnet"), crashed, []runtime.Object{nodeReadySince("node-a", 8*time.Minute)}), "It is ready again since ", "", 0},
		"one pod says nothing":   {join(lost("kindnet"), crashed, []runtime.Object{nodeReadySince("node-a", 90*time.Hour)}), "", "helm-controller kindnet", 0},
		"another node":           {join(lost("kindnet"), lost("dns"), onNode("node-b", "web", 2, "Error", 1, 8*time.Minute)), "2 workload(s) on it", "web", 0},
		"it crashed much later":  {join(lost("kindnet"), lost("dns"), onNode("node-a", "web", 2, "Error", 1, 2*time.Minute)), "2 workload(s) on it", "web", 0},
		"out of memory":          {join(lost("kindnet"), lost("dns"), onNode("node-a", "web", 2, "OOMKilled", 137, 8*time.Minute)), "2 workload(s) on it", "web", 0},
		"one does not come back": {join(lost("kindnet"), lost("dns"), down()), "2 workload(s) on it", "", 1},
		"not together":           {join(lost("kindnet"), onNode("node-a", "dns", 1, "Unknown", 255, 20*time.Minute)), "", "dns kindnet", 0},
	} {
		t.Run(name, func(t *testing.T) {
			r, text := scanOf(t, answerLogs(fake.NewSimpleClientset(c.objs...)), nil)
			notes := strings.Join(r.Notes, "\n")
			if strings.Contains(notes, "node node-a, or only its container runtime, restarted at") != (c.note != "") || !strings.Contains(notes, c.note) {
				t.Errorf("notes: %s", notes)
			}
			var names []string
			for _, it := range r.Restarted {
				names = append(names, it.Target.Name)
			}
			if got := strings.Join(names, " "); got != c.restarted || len(r.Items) != c.items {
				t.Errorf("restarted %q, %d items\n%s", got, len(r.Items), text)
			}
		})
	}
}

// Incident 06 after the rollback: the workload that the message names is fine again.
func TestStepAfterARollback(t *testing.T) {
	const said = "Helm upgrade failed for release storefront/storefront with chart podinfo@6.16.0: timeout waiting for: [Deployment/storefront/storefront-podinfo status: 'InProgress']: context deadline exceeded"
	entry := func(v int64, status, chart, digest string) any {
		return map[string]any{"name": "storefront", "version": v, "status": status, "chartVersion": chart, "configDigest": digest}
	}
	for name, c := range map[string]struct {
		remediated string
		history    []any
		want, not  string
	}{
		"only values":    {"RollbackSucceeded", []any{entry(3, "deployed", "6.16.0", "sha256:a"), entry(2, "failed", "6.16.0", "sha256:b"), entry(1, "superseded", "6.16.0", "sha256:a")}, "look at what the update changed in the values (the chart is 6.16.0 as before) of helmrelease/storefront/storefront, because deployment/storefront/storefront-podinfo did not get ready with it. Flux went back, so the old version runs now", "kubetective scan"},
		"a new chart":    {"RollbackSucceeded", []any{entry(3, "deployed", "6.15.0", "sha256:a"), entry(2, "failed", "6.16.0", "sha256:a")}, "in the chart (from 6.15.0 to 6.16.0, with the same values) of", ""},
		"no history":     {"RollbackSucceeded", nil, "in the values or the chart of helmrelease/storefront/storefront", ""},
		"removed":        {"UninstallSucceeded", nil, "Flux removed the release after that, so nothing of it runs now", "old version"},
		"not taken back": {"", nil, "look at deployment/storefront/storefront-podinfo first: kubetective investigate deployment/storefront-podinfo -n storefront", "old version"},
	} {
		t.Run(name, func(t *testing.T) {
			conds := []any{condAgo("Ready", "False", "UpgradeFailed", said, 20*time.Minute), condAgo("Released", "False", "UpgradeFailed", said, 20*time.Minute)}
			if c.remediated != "" {
				conds = append(conds, condAgo("Remediated", "True", c.remediated, "done", 19*time.Minute))
			}
			r := scanAll(t, nil, customObj("helm.toolkit.fluxcd.io/v2", "HelmRelease", "storefront", "storefront", map[string]any{
				"spec":   map[string]any{"interval": "30m", "chart": map[string]any{"spec": map[string]any{"chart": "podinfo", "sourceRef": map[string]any{"kind": "HelmRepository", "name": "charts"}}}},
				"status": map[string]any{"history": c.history, "conditions": conds}}))
			if len(r.Items) != 1 || !strings.Contains(r.Items[0].Next, c.want) || c.not != "" && strings.Contains(r.Items[0].Next, c.not) {
				t.Errorf("%+v", r.Items)
			}
		})
	}
}

// The step quotes the log only when the cause does not.
func TestStepDoesNotRepeatTheCause(t *testing.T) {
	const line = "FATAL: relation \"invoice_lines\" already exists, and this is a long line that goes on for a while so that one of the two is cut"
	w := healthy("api")
	w.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", RestartCount: 4, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1, FinishedAt: ago(time.Minute)}}}
	c := onceCluster(w)
	c.PrependReactor("get", "pods/log", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &runtime.Unknown{Raw: []byte(line)}, nil
	})
	r, text := scanOf(t, c, nil)
	if len(r.Items) != 1 || !strings.Contains(r.Items[0].Cause, "FATAL") || strings.Contains(r.Items[0].Next, "FATAL") || !strings.Contains(r.Items[0].Next, "fix what that line of the log of deployment/api names") {
		t.Errorf("%s", text)
	}
	if text := fmt.Sprint(r.WithoutLogs().Items[0].Next); strings.Contains(text, "invoice") {
		t.Errorf("slack: %s", text)
	}
}

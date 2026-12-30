package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

var now = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }

// pod is a ready pod in namespace prod, a day old, changed by the given options.
func pod(name string, change ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: ago(24 * time.Hour)},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: ago(23 * time.Hour)}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}},
		},
	}
	for _, c := range change {
		c(p)
	}
	return p
}

func owner(kind, name string) func(*corev1.Pod) {
	return func(p *corev1.Pod) { p.OwnerReferences = []metav1.OwnerReference{{Kind: kind, Name: name}} }
}

// of makes the pod belong to a Deployment, through a ReplicaSet.
func of(deployment string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Labels = map[string]string{"pod-template-hash": "7f84c9"}
		owner("ReplicaSet", deployment+"-7f84c9")(p)
	}
}

func crashing(p *corev1.Pod) {
	p.Status.ContainerStatuses[0].State.Waiting = &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}
}

func restartedAgo(d time.Duration, reason string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: reason, ExitCode: 137, FinishedAt: ago(d)}
	}
}

func notReadySince(d time.Duration) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Status.Conditions[0].Status = corev1.ConditionFalse
		p.Status.Conditions[0].LastTransitionTime = ago(d)
	}
}

// evicted pods keep their conditions, but often no container statuses.
func evicted(d time.Duration) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		notReadySince(d)(p)
		p.Status.Phase, p.Status.Reason, p.Status.ContainerStatuses = corev1.PodFailed, "Evicted", nil
	}
}

func succeeded(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }

func deleting(p *corev1.Pod) { t := ago(time.Second); p.DeletionTimestamp = &t }

// verdicts answers by pod name. A pod without one gets no hypothesis.
type verdicts struct {
	mu    sync.Mutex
	asked []*api.InvestigationRequest
	byPod map[string]*api.InvestigationResult
	err   map[string]error
}

func (v *verdicts) Investigate(_ context.Context, r *api.InvestigationRequest) (*api.InvestigationResult, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.asked = append(v.asked, r)
	if err := v.err[r.Target.Name]; err != nil {
		return nil, err
	}
	if res := v.byPod[r.Target.Name]; res != nil {
		return res, nil
	}
	return &api.InvestigationResult{Incident: &model.IncidentSummary{}}, nil
}

func verdict(sev model.Severity, score float64, cat model.HypothesisCategory, claim string) *api.InvestigationResult {
	return &api.InvestigationResult{
		Incident:   &model.IncidentSummary{Status: "BROKEN", Severity: sev},
		Hypotheses: []model.Hypothesis{{Category: cat, Claim: claim, Score: &model.ScoreBreakdown{Score: score}}},
	}
}

func run(t *testing.T, inv api.Investigator, opt Options, pods ...*corev1.Pod) *Result {
	t.Helper()
	objs := make([]runtime.Object, len(pods))
	for i, p := range pods {
		objs[i] = p
	}
	opt.Now, opt.Since = now, 30*time.Minute
	res, err := Run(context.Background(), fake.NewClientset(objs...), inv, opt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// summary is "target pods/total symptom" for each item, without a verdict.
func summary(r *Result) string {
	var out []string
	for _, it := range r.Items {
		out = append(out, fmt.Sprintf("%s %d/%d %s", it.Target, it.Pods, it.PodsTotal, it.Symptom))
	}
	return strings.Join(out, "; ")
}

func TestWhatIsBroken(t *testing.T) {
	static := func(name string) *corev1.Pod { return pod(name, owner("Node", "cp-1"), crashing) }
	failedJob := func(name, job string, d time.Duration) *corev1.Pod {
		return pod(name, owner("Job", job), evicted(d))
	}
	cases := []struct {
		name string
		pods []*corev1.Pod
		want string
	}{
		{"grouped by deployment", []*corev1.Pod{pod("c-1", of("checkout"), crashing), pod("c-2", of("checkout"), crashing), pod("c-3", of("checkout"))},
			"deployment/prod/checkout 2/3 CrashLoopBackOff"},
		{"replica set without a deployment", []*corev1.Pod{pod("a", owner("ReplicaSet", "solo"), crashing)}, "replicaset/prod/solo 1/1 CrashLoopBackOff"},
		{"static pods are not one workload", []*corev1.Pod{static("etcd-cp-1"), static("kube-apiserver-cp-1")},
			"pod/prod/etcd-cp-1 1/1 CrashLoopBackOff; pod/prod/kube-apiserver-cp-1 1/1 CrashLoopBackOff"},

		{"old evicted litter", []*corev1.Pod{pod("e", of("web"), evicted(5*time.Hour)), pod("w", of("web"))}, ""},
		{"litter does not widen a failure", []*corev1.Pod{pod("a", of("web"), evicted(5*time.Hour)), pod("b", of("web"), evicted(6*time.Hour)), pod("c", of("web"), crashing), pod("d", of("web"))},
			"deployment/prod/web 1/2 CrashLoopBackOff"},
		{"never recovered", []*corev1.Pod{pod("e", evicted(5*time.Hour))}, "pod/prod/e 1/1 Evicted"},
		{"long running, evicted just now", []*corev1.Pod{pod("e", of("web"), evicted(2*time.Minute)), pod("w", of("web"))}, "deployment/prod/web 1/2 Evicted"},
		{"a terminating pod is no sign of health", []*corev1.Pod{pod("e", of("web"), evicted(5*time.Hour)), pod("w", of("web"), deleting)}, "deployment/prod/web 1/1 Evicted"},

		{"cron job recovered", []*corev1.Pod{failedJob("a", "backup-29000000", 5*time.Hour), pod("b", owner("Job", "backup-29000060"), succeeded)}, ""},
		{"cron job still failing", []*corev1.Pod{failedJob("a", "backup-29000000", 5*time.Minute), failedJob("b", "backup-29000005", time.Minute)}, "cronjob/prod/backup 2/2 Evicted"},
		{"single job", []*corev1.Pod{failedJob("a", "migrate-v2", 5*time.Hour)}, "job/prod/migrate-v2 1/1 Evicted"},

		{"recent restart", []*corev1.Pod{pod("a", restartedAgo(10*time.Minute, "OOMKilled"))}, "pod/prod/a 1/1 restarted: OOMKilled"},
		{"restart without a reason", []*corev1.Pod{pod("a", restartedAgo(10*time.Minute, ""))}, "pod/prod/a 1/1 restarted: exit code 137"},
		{"old restart", []*corev1.Pod{pod("a", restartedAgo(2*time.Hour, "OOMKilled"))}, ""},
		{"clean exit", []*corev1.Pod{pod("a", restartedAgo(time.Minute, "Completed"))}, ""},
		{"pod that is down before one that is up", []*corev1.Pod{pod("a", of("web"), restartedAgo(time.Minute, "Error")), pod("b", of("web"), crashing)}, "deployment/prod/web 2/2 CrashLoopBackOff"},

		{"starting", []*corev1.Pod{pod("a", notReadySince(30*time.Second))}, ""},
		{"crashed and starting again", []*corev1.Pod{pod("a", notReadySince(30*time.Second), restartedAgo(40*time.Second, "Error"))}, "pod/prod/a 1/1 restarted: Error"},
		{"never ready", []*corev1.Pod{pod("a", notReadySince(5*time.Minute))}, "pod/prod/a 1/1 NotReady"},
		{"finished", []*corev1.Pod{pod("a", succeeded)}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// A failed pod of a Job counts while its Job is there and failed too.
			objs := []runtime.Object{}
			for _, p := range c.pods {
				objs = append(objs, p)
				if p.Status.Phase == corev1.PodFailed && len(p.OwnerReferences) > 0 && p.OwnerReferences[0].Kind == "Job" {
					objs = append(objs, job(p.OwnerReferences[0].Name, "", 25*time.Hour, true))
				}
			}
			if got := summary(scanObjects(t, Options{}, objs...)); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestInvestigatesOnePodPerWorkload(t *testing.T) {
	v := &verdicts{}
	run(t, v, Options{}, pod("a", of("web"), evicted(5*time.Hour)), pod("b", of("web"), crashing), pod("c", of("web"), crashing))
	if len(v.asked) != 1 || v.asked[0].Target != (model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "b"}) {
		t.Fatalf("asked = %+v, want pod b once", v.asked)
	}
	if w := v.asked[0].Window; !w.End.Equal(now) || w.End.Sub(w.Start) != 30*time.Minute {
		t.Errorf("window = %+v", w)
	}
}

func TestRanking(t *testing.T) {
	wide := verdict(model.SevHigh, 0.5, model.CatMemory, "bug")
	wide.Dependents = make([]model.Dependent, 3)
	v := &verdicts{
		byPod: map[string]*api.InvestigationResult{
			"victim":   verdict(model.SevCritical, 0.99, model.CatUpstream, "db is down"),
			"warning":  verdict(model.SevWarning, 0.9, model.CatMemory, "slow"),
			"critical": verdict(model.SevCritical, 0.6, model.CatMemory, "db crashed, password=hunter2hunter2"),
			"wide":     wide,
			"sure":     verdict(model.SevHigh, 0.9, model.CatMemory, "sure"),
		},
		err: map[string]error{"error": errors.New("api timeout")},
	}
	var pods []*corev1.Pod
	for _, n := range []string{"victim", "warning", "critical", "wide", "sure", "error"} {
		pods = append(pods, pod(n, crashing))
	}
	res := run(t, v, Options{}, pods...)
	var order []string
	for _, it := range res.Items {
		order = append(order, it.Target.Name)
		if it.Target.Name == "error" && (it.Error != "api timeout" || it.Status != model.StatusUnknown) {
			t.Errorf("failed investigation = %+v", it)
		}
		if strings.Contains(it.Cause, "hunter2") {
			t.Errorf("secret in cause: %s", it.Cause)
		}
	}
	if got := strings.Join(order, " "); got != "critical wide sure error warning victim" {
		t.Errorf("order = %s", got)
	}
}

func TestMax(t *testing.T) {
	v := &verdicts{}
	res := run(t, v, Options{Max: 1}, pod("a", crashing), pod("b1", of("big"), crashing), pod("b2", of("big"), crashing), pod("c", crashing))
	if len(res.Items) != 1 || res.Items[0].Target.Name != "big" || res.Skipped != 2 || len(v.asked) != 1 {
		t.Errorf("items = %s, skipped = %d, asked = %d", summary(res), res.Skipped, len(v.asked))
	}
	var out bytes.Buffer
	res.Text(&out)
	if !strings.Contains(out.String(), "3 broken workload(s)") || !strings.Contains(out.String(), "2 more not investigated") {
		t.Errorf("text = %s", &out)
	}
}

func TestNothingBroken(t *testing.T) {
	res := run(t, &verdicts{}, Options{}, pod("a"))
	var text, md bytes.Buffer
	res.Text(&text)
	res.Markdown(&md, func(s string) string { return s })
	if !strings.Contains(text.String(), "nothing is broken (1 pods checked)") || !strings.Contains(md.String(), "Nothing is broken") {
		t.Errorf("text = %q, markdown = %q", &text, &md)
	}
	if b, _ := json.Marshal(res); !strings.Contains(string(b), `"items":[]`) {
		t.Errorf("json = %s, want an empty list", b)
	}
}

func TestOutput(t *testing.T) {
	v := &verdicts{
		byPod: map[string]*api.InvestigationResult{"c-1": verdict(model.SevHigh, 0.87, model.CatMemory, "a|b")},
		err:   map[string]error{"j-1": errors.New("api timeout")},
	}
	v.byPod["c-1"].Dependents = make([]model.Dependent, 2)
	res := run(t, v, Options{}, pod("c-1", of("checkout"), crashing), pod("j-1", owner("Job", "migrate"), crashing))
	var text, md bytes.Buffer
	res.Text(&text)
	for _, want := range []string{
		"deployment/prod/checkout  (1/1 pods failing)", "a|b (87%)", "2 workload(s) call it",
		"kubetective investigate deployment/checkout -n prod",
		"could not be investigated: api timeout",
		"kubetective investigate job/migrate -n prod",
	} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text misses %q:\n%s", want, &text)
		}
	}
	res.Markdown(&md, func(s string) string { return strings.ReplaceAll(s, "|", `\|`) })
	if !strings.Contains(md.String(), `| 1 | deployment/prod/checkout | HIGH | 1/1 | a\|b (87%) |`) {
		t.Errorf("markdown = %s", &md)
	}
}

func TestPagination(t *testing.T) {
	client := fake.NewClientset()
	pages := map[string]*corev1.PodList{
		"":   {ListMeta: metav1.ListMeta{Continue: "p2"}, Items: []corev1.Pod{*pod("a", of("web"), crashing)}},
		"p2": {Items: []corev1.Pod{*pod("b", of("web"), crashing)}},
	}
	client.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		opts := a.(k8stesting.ListActionImpl).ListOptions
		if opts.Limit != pageSize {
			t.Errorf("limit = %d", opts.Limit)
		}
		return true, pages[opts.Continue], nil
	})
	res, err := Run(context.Background(), client, &verdicts{}, Options{Now: now})
	if err != nil || res.PodsScanned != 2 || summary(res) != "deployment/prod/web 2/2 CrashLoopBackOff" {
		t.Errorf("got %+v, %v", res, err)
	}
}

func TestRunFails(t *testing.T) {
	client := fake.NewClientset()
	client.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	if _, err := Run(context.Background(), client, &verdicts{}, Options{}); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("list error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, fake.NewClientset(pod("a", crashing)), &verdicts{}, Options{Now: now}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled scan = %v", err)
	}
}

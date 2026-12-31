package alertgroup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

func dep(name string) model.ResourceRef {
	return model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: name}
}

func podRef(name string) model.ResourceRef {
	return model.ResourceRef{Kind: "pod", Namespace: "prod", Name: name}
}

func result(cat model.HypothesisCategory, id, claim string, score float64) *api.InvestigationResult {
	return &api.InvestigationResult{
		Incident:   &model.IncidentSummary{Status: "BROKEN", Severity: model.SevHigh, Confidence: score},
		Hypotheses: []model.Hypothesis{{ID: id, Category: cat, Claim: claim, Score: &model.ScoreBreakdown{Score: score}}},
	}
}

func nodeDown(name string) *api.InvestigationResult {
	return result(model.CatNodeDown, "nodenotready."+name, "Node "+name+" is not ready", 0.94)
}

func webhook(score float64) *api.InvestigationResult {
	return result(model.CatCreateBlocked, "x", "Pods cannot be created: the admission webhook check.example.com does not answer", score)
}

func noFault() *api.InvestigationResult {
	return &api.InvestigationResult{Incident: &model.IncidentSummary{Status: "HEALTHY"}}
}

// world answers investigations from a table and remembers what was asked.
type world struct {
	results map[string]*api.InvestigationResult
	asked   []string
	pods    map[string]*corev1.Pod
	takes   time.Duration
}

func (w *world) options() Options {
	return Options{
		Investigate: func(ctx context.Context, t model.ResourceRef, _ *model.FiringAlert) (*api.InvestigationResult, error) {
			w.asked = append(w.asked, t.Name)
			if w.takes > 0 {
				select {
				case <-time.After(w.takes):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			r := w.results[t.Name]
			if r == nil {
				return nil, errors.New("connection refused")
			}
			out := *r
			inc := *r.Incident
			inc.Target, out.Incident = t, &inc
			return &out, nil
		},
		Pod: func(_ context.Context, _, name string) (*corev1.Pod, error) {
			if p := w.pods[name]; p != nil {
				return p, nil
			}
			return nil, errors.New("forbidden")
		},
	}
}

func payload(alerts ...alert.Single) *alert.Payload {
	return &alert.Payload{Kind: alert.Alertmanager, Target: alerts[0].Target, AlertName: alerts[0].Name, Alerts: alerts}
}

func says(g *model.AlertGroup) string {
	var out []string
	add := func(head string, list []model.GroupedAlert) {
		for _, a := range list {
			s := head + " " + a.Alert + " " + strings.TrimPrefix(strings.TrimPrefix(a.Target, "deployment/prod/"), "pod/prod/")
			if a.Reason != "" {
				s += ": " + a.Reason
			}
			out = append(out, s)
		}
	}
	for _, c := range g.Causes {
		s := "cause " + c.ID
		if c.Behind != "" {
			s += " behind " + c.Behind
		}
		out = append(out, s)
		add("explains", c.Explains)
		add("possible", c.Possible)
	}
	add("not", g.NotExplained)
	return strings.Join(out, "\n")
}

const (
	notReady = "KubePodNotReady"
	cpu      = "CPUThrottlingHigh"
)

func TestOneAnswerForManyAlerts(t *testing.T) {
	missing := result(model.CatMissingConfig, "x", "Missing ConfigMap settings", 0.95)
	gone := &api.InvestigationResult{Incident: &model.IncidentSummary{Status: model.StatusNoData}}
	unknown := &api.InvestigationResult{Incident: &model.IncidentSummary{Status: "BROKEN", Unexplained: []string{"not ready"}}}
	env := func(key string) *api.InvestigationResult {
		return result(model.CatMissingConfig, "x", "Missing "+key+`ConfigMap "env": the pod references it and cannot start without it`, 0.9)
	}
	for name, c := range map[string]struct {
		results map[string]*api.InvestigationResult
		alerts  []alert.Single
		want    string
	}{
		"the same missing object": {
			map[string]*api.InvestigationResult{"a": env(""), "b": env("")},
			[]alert.Single{{Name: notReady, Target: dep("a")}, {Name: notReady, Target: dep("b")}, {Name: cpu, Target: dep("b")}},
			"cause configmap/prod/env\nexplains KubePodNotReady a\nexplains KubePodNotReady b\npossible CPUThrottlingHigh b: the alert is about something else"},
		"the same name in two namespaces": {
			map[string]*api.InvestigationResult{"a": env(""), "b": env("")},
			[]alert.Single{{Name: notReady, Target: dep("a")}, {Name: notReady, Target: model.ResourceRef{Kind: "deployment", Namespace: "test", Name: "b"}}},
			"not KubePodNotReady a: another cause was found: Missing ConfigMap \"env\": the pod references it and cannot start without it (90%)\nnot KubePodNotReady deployment/test/b: another cause was found: Missing ConfigMap \"env\": the pod references it and cannot start without it (90%)"},
		"one cause, and what it does not explain": {
			map[string]*api.InvestigationResult{"a": nodeDown("node-7"), "b": nodeDown("node-7"), "c": missing, "d": noFault(), "e": gone, "g": unknown},
			[]alert.Single{{Name: notReady, Target: dep("a")}, {Name: notReady, Target: dep("b")}, {Name: "OurOwnAlert", Target: dep("b")}, {Name: cpu, Target: dep("a")},
				{Name: notReady, Target: dep("c")}, {Name: notReady, Target: dep("d")}, {Name: notReady, Target: dep("e")}, {Name: notReady, Target: dep("f")}, {Name: notReady, Target: dep("g")}, {Name: "Watchdog"}},
			`cause node/node-7
explains KubePodNotReady a
explains KubePodNotReady b
possible OurOwnAlert b: the meaning of this alert is not known
possible CPUThrottlingHigh a: the alert is about something else
not KubePodNotReady c: another cause was found: Missing ConfigMap settings (95%)
not KubePodNotReady d: no Kubernetes fault was found
not KubePodNotReady e: the target could not be read
not KubePodNotReady f: could not be investigated, see the server log
not KubePodNotReady g: it is broken, and the cause is unknown
not Watchdog : it names no Kubernetes target`},
		"two nodes are two causes": {
			map[string]*api.InvestigationResult{"a": nodeDown("node-7"), "b": nodeDown("node-8")},
			[]alert.Single{{Name: notReady, Target: dep("a")}, {Name: notReady, Target: dep("b")}},
			"not KubePodNotReady a: another cause was found: Node node-7 is not ready (94%)\nnot KubePodNotReady b: another cause was found: Node node-8 is not ready (94%)"},
		"the same verdict of one's own is not shared": {
			map[string]*api.InvestigationResult{"a": missing, "b": missing},
			[]alert.Single{{Name: notReady, Target: dep("a")}, {Name: notReady, Target: dep("b")}},
			"not KubePodNotReady a: another cause was found: Missing ConfigMap settings (95%)\nnot KubePodNotReady b: another cause was found: Missing ConfigMap settings (95%)"},
		"not sure enough": {
			map[string]*api.InvestigationResult{"a": webhook(0.95), "b": webhook(0.6)},
			[]alert.Single{{Name: notReady, Target: dep("a")}, {Name: notReady, Target: dep("b")}},
			"not KubePodNotReady a: another cause was found: Pods cannot be created: the admission webhook check.example.com does not answer (95%)\nnot KubePodNotReady b: another cause was found: Pods cannot be created: the admission webhook check.example.com does not answer (60%)"},
		"a namespace says too little": {
			map[string]*api.InvestigationResult{"a": webhook(0.95), "b": webhook(0.95), "prod": webhook(0.95)},
			[]alert.Single{{Name: notReady, Target: dep("a")}, {Name: notReady, Target: dep("b")}, {Name: notReady, Target: model.ResourceRef{Kind: "namespace", Namespace: "prod", Name: "prod"}}},
			"cause admission/check.example.com\nexplains KubePodNotReady a\nexplains KubePodNotReady b\npossible KubePodNotReady namespace/prod: the alert names only the namespace"},
	} {
		t.Run(name, func(t *testing.T) {
			w := &world{results: c.results}
			ans, err := Run(context.Background(), payload(c.alerts...), w.options())
			if err != nil {
				t.Fatal(err)
			}
			if got := says(ans.Group); got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

func member(name, rs, node string, ready corev1.ConditionStatus) *corev1.Pod {
	yes := true
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: rs, UID: types.UID(rs), Controller: &yes}}},
		Spec: corev1.PodSpec{NodeName: node}, Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}}}}
}

func TestPodsOfOneReplicaSet(t *testing.T) {
	const no, yes = corev1.ConditionFalse, corev1.ConditionTrue
	w := &world{
		results: map[string]*api.InvestigationResult{"a-1": nodeDown("node-7"), "b-1": nodeDown("node-7"), "x-1": nodeDown("node-7")},
		pods: map[string]*corev1.Pod{"a-1": member("a-1", "a", "node-7", no), "a-2": member("a-2", "a", "node-7", no), "a-3": member("a-3", "a", "node-8", no),
			"a-4": member("a-4", "a", "node-7", yes), "b-1": member("b-1", "b", "node-7", no)},
	}
	var alerts []alert.Single
	for _, n := range []string{"a-1", "a-2", "a-3", "a-4", "b-1", "x-1"} {
		alerts = append(alerts, alert.Single{Name: notReady, Target: podRef(n)})
	}
	ans, err := Run(context.Background(), payload(alerts...), w.options())
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(w.asked, " "); got != "a-1 b-1 x-1" { // x-1 may not be read, so it stays alone
		t.Errorf("investigated %s", got)
	}
	want := "cause node/node-7\nexplains KubePodNotReady a-1\nexplains KubePodNotReady a-2\nexplains KubePodNotReady b-1\nexplains KubePodNotReady x-1\n" +
		"possible KubePodNotReady a-3: this pod runs on another node than a-1\npossible KubePodNotReady a-4: this pod is ready now"
	if got := says(ans.Group); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestTheWorkloadBehindAService(t *testing.T) {
	upstream := result(model.CatUpstream, "upstream.db", "Upstream dependency: service db has no ready endpoints", 0.92)
	upstream.Observations = []model.Observation{{ID: "o1", Kind: "dependency.state", Resource: model.ResourceRef{Kind: "service", Namespace: "prod", Name: "db"}}}
	db := result(model.CatMissingConfig, "x", "Missing ConfigMap db", 0.95)
	db.Dependents = []model.Dependent{{Workload: "deployment/prod/orders", Service: "db"}}
	other := result(model.CatMissingConfig, "x", "Missing ConfigMap other", 0.95)
	other.Dependents = []model.Dependent{{Workload: "deployment/prod/orders", Service: "cache"}}
	g := func(names ...string) string {
		var alerts []alert.Single
		for _, n := range names {
			alerts = append(alerts, alert.Single{Name: notReady, Target: dep(n)})
		}
		w := &world{results: map[string]*api.InvestigationResult{"orders": upstream, "db": db, "cache": other}}
		ans, err := Run(context.Background(), payload(alerts...), w.options())
		if err != nil {
			t.Fatal(err)
		}
		return says(ans.Group)
	}
	if got := g("orders", "db"); got != "cause service/prod/db behind deployment/prod/db\nexplains KubePodNotReady orders\nexplains KubePodNotReady db: this is what the others need" {
		t.Errorf("got\n%s", got)
	}
	if got := g("orders", "cache"); strings.Contains(got, "cause service") {
		t.Errorf("another service: got\n%s", got)
	}
}

func TestLimitsOfAnAnswer(t *testing.T) {
	w := &world{results: map[string]*api.InvestigationResult{}}
	var alerts []alert.Single
	for i := range 40 {
		n := fmt.Sprintf("w-%d", i)
		w.results[n] = nodeDown("node-7")
		alerts = append(alerts, alert.Single{Name: notReady, Target: dep(n)})
	}
	ans, err := Run(context.Background(), payload(alerts...), w.options())
	if err != nil || len(w.asked) != MaxTargets || len(ans.Left) != 40-MaxTargets || len(ans.Group.NotExplained) != 40-MaxTargets {
		t.Fatalf("asked %d, left %d, %v", len(w.asked), len(ans.Left), err)
	}
	if text := report.Group(ans.Group, model.ResultMeta{}, nil); ans.Group.NotInvestigated != 40-MaxTargets || !strings.Contains(text, "40 alerts are firing for 40 targets. 30 of them were not looked at.") {
		t.Errorf("%d not investigated:\n%s", ans.Group.NotInvestigated, text)
	}
	if r := ans.Group.NotExplained[0].Reason; r != "not looked at, because one answer covers 10 targets" {
		t.Errorf("reason %q", r)
	}

	// The time ends. What was found is still an answer.
	w.asked, w.takes = nil, 40*time.Millisecond
	opt := w.options()
	opt.Budget = 100 * time.Millisecond
	ans, err = Run(context.Background(), payload(alerts[:8]...), opt)
	if err != nil || len(ans.Results) == 0 || len(ans.Left) == 0 || len(ans.Results) > 3 {
		t.Fatalf("results %d, left %d, %v", len(ans.Results), len(ans.Left), err)
	}
	if _, err := Run(context.Background(), payload(alert.Single{Target: dep("p")}, alert.Single{Target: dep("q")}), (&world{}).options()); err == nil {
		t.Error("nothing could be investigated, and there is an answer")
	}
}

// "No fault was found" is no news about something that could not be read, or that is
// held back because it is too young.
func TestNoFaultSaysWhatWasNotRead(t *testing.T) {
	blind, young := noFault(), noFault()
	blind.EvidenceGaps = []model.EvidenceGap{{Category: model.GapPermission, Expected: "nodes", Description: "no permission to read nodes"}}
	young.Incident.Note = "One container failed 2 minutes ago."
	w := &world{results: map[string]*api.InvestigationResult{"a": blind, "b": young, "c": noFault()}}
	ans, err := Run(context.Background(), payload(alert.Single{Name: cpu, Target: dep("a")}, alert.Single{Name: cpu, Target: dep("b")}, alert.Single{Name: cpu, Target: dep("c")}), w.options())
	if err != nil {
		t.Fatal(err)
	}
	want := `not CPUThrottlingHigh a: no Kubernetes fault was found. Not checked: nodes (access denied)
not CPUThrottlingHigh b: no Kubernetes fault was found. One container failed 2 minutes ago
not CPUThrottlingHigh c: no Kubernetes fault was found`
	if got := says(ans.Group); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

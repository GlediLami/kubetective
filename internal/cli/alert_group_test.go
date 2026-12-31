package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// chat is an answerer without a cluster. Every target in broken fails because of
// node-7, and own has a cause of its own.
type chat struct {
	*answerer
	t    time.Time
	said []string
	fail error
	// other are the causes of single workloads, severity is that of all.
	other    map[string]model.Hypothesis
	severity model.Severity
}

func newChat() *chat {
	c := &chat{severity: model.SevHigh, t: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}
	c.answerer = &answerer{window: time.Hour, baseURL: "https://kt.example.com", now: func() time.Time { return c.t }, said: map[string]*explained{},
		send: func(_ context.Context, _ *alert.Payload, text, link string) (string, error) {
			if c.fail != nil {
				return "", c.fail
			}
			c.said = append(c.said, text+"\n"+link)
			return "slack", nil
		},
		investigate: func(_ context.Context, target model.ResourceRef, _ time.Duration, f *model.FiringAlert) (*api.InvestigationResult, error) {
			h := model.Hypothesis{ID: "nodenotready.node-7", Category: model.CatNodeDown, Claim: "Node node-7 is not ready"}
			if strings.HasPrefix(target.Name, "own") {
				h = model.Hypothesis{ID: "x", Category: model.CatMissingConfig, Claim: "Missing ConfigMap " + target.Name}
			}
			if o, ok := c.other[target.Name]; ok {
				h = o
			}
			h.Score = &model.ScoreBreakdown{Score: 0.94}
			res := &api.InvestigationResult{Alert: f, Incident: &model.IncidentSummary{Target: target, Status: "NOT READY", Severity: c.severity, Confidence: 0.94},
				Who: &model.Who{Side: model.SidePlatform, Reason: "The node is not ready."}, Meta: model.ResultMeta{RecordID: "incident-1-" + target.Name}}
			switch {
			case strings.HasPrefix(target.Name, "svc-"):
				h.ID, h.Category, h.Claim = "upstream.db", model.CatUpstream, "Upstream dependency: service db has no ready endpoints"
				if o, ok := c.other[target.Name]; ok {
					h.Claim = o.Claim
				}
				res.Observations = []model.Observation{{ID: "o1", Kind: "dependency.state", Resource: model.ResourceRef{Kind: "service", Namespace: "prod", Name: "db"}}}
			case target.Name == "own-db":
				res.Dependents = []model.Dependent{{Workload: "deployment/prod/svc-a", Service: "db"}}
			}
			res.Hypotheses = []model.Hypothesis{h}
			return res, nil
		}}
	return c
}

func (c *chat) alert(t *testing.T, kind alert.Kind, name string, targets ...string) string {
	t.Helper()
	p := &alert.Payload{Kind: kind, AlertName: name, SourceID: "P1"}
	for _, n := range targets {
		p.Alerts = append(p.Alerts, alert.Single{Name: name, Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: n}})
	}
	p.Target = p.Alerts[0].Target
	n := len(c.said)
	if err := c.handle(context.Background(), p); err != nil && c.fail == nil {
		t.Fatal(err)
	}
	return strings.Join(c.said[n:], "\n---\n")
}

func TestOneAnswerThenPointers(t *testing.T) {
	const notReady = "KubePodNotReady"
	c := newChat()
	c.fail = errors.New("slack is down")
	c.alert(t, alert.Alertmanager, notReady, "a", "b")
	c.fail = nil
	full := c.alert(t, alert.Alertmanager, notReady, "a", "b")
	if !strings.Contains(full, "2 alerts are firing for 2 targets. The causes below explain 2 of them.\n\nCommon cause (94%): node node-7 is not ready\nWho acts: platform.") ||
		!strings.Contains(full, "https://kt.example.com/incidents/incident-1-a") {
		t.Errorf("the first answer that arrives must be the full one:\n%s", full)
	}
	c.t = c.t.Add(2 * time.Minute)
	got := c.alert(t, alert.Grafana, notReady, "c", "d")
	if !strings.Contains(got, "Common cause (94%): node node-7 is not ready\nAnswered at 12:00 UTC, record incident-1-a.\nExplained (2):\n") || strings.Contains(got, "Who acts") {
		t.Errorf("a second group:\n%s", got)
	}
	if got = c.alert(t, alert.Alertmanager, notReady, "e"); got != "KubePodNotReady is firing.\ndeployment/prod/e: NOT READY\nSame cause as before (94%): Node node-7 is not ready\nAnswered at 12:00 UTC, record incident-1-a.\nhttps://kt.example.com/incidents/incident-1-a" {
		t.Errorf("a single alert:\n%s", got)
	}
	// Something new in a group is never lost behind a pointer.
	if got = c.alert(t, alert.Alertmanager, notReady, "f", "g", "own"); !strings.Contains(got, "Answered at 12:00 UTC") || !strings.Contains(got, "Not explained (1):\n  - KubePodNotReady on deployment/prod/own: another cause was found: Missing ConfigMap own (94%)") {
		t.Errorf("with another problem:\n%s", got)
	}
	if got = c.alert(t, alert.Alertmanager, notReady, "own"); !strings.Contains(got, "Cause (94%): Missing ConfigMap own") {
		t.Errorf("another cause gets its own answer:\n%s", got)
	}
	// An incident in PagerDuty is another place, so it gets the full text once.
	if got = c.alert(t, alert.PagerDuty, notReady, "e"); !strings.Contains(got, "Who acts: platform") {
		t.Errorf("pagerduty:\n%s", got)
	}
	// A person gets a whole answer.
	if got = c.alert(t, alert.Slack, "", "e"); !strings.Contains(got, "Who acts: platform") {
		t.Errorf("a command:\n%s", got)
	}
	c.t = c.t.Add(13 * time.Minute)
	if got = c.alert(t, alert.Alertmanager, notReady, "e"); !strings.Contains(got, "Who acts: platform") {
		t.Errorf("after 15 minutes:\n%s", got)
	}
}

func TestPointersEnd(t *testing.T) {
	c := newChat()
	c.alert(t, alert.Alertmanager, "KubePodNotReady", "a")
	for i := range maxPointers {
		got := c.alert(t, alert.Alertmanager, "KubePodNotReady", fmt.Sprintf("b-%d", i))
		if last := strings.Contains(got, "Until 12:15 UTC, further alerts with this cause are answered here only when they say something new."); got == "" || last != (i == maxPointers-1) {
			t.Errorf("pointer %d:\n%s", i+1, got)
		}
	}
	// A new workload is named, and only once.
	if got := c.alert(t, alert.Alertmanager, "KubePodNotReady", "c"); !strings.Contains(got, "Also affected:\n  - KubePodNotReady on deployment/prod/c\n") || strings.Contains(got, "NOT READY") {
		t.Errorf("a new workload:\n%s", got)
	}
	if got := c.alert(t, alert.Alertmanager, "KubePodNotReady", "c"); got != "" {
		t.Errorf("one too many:\n%s", got)
	}
	// An alert that is about something else is not covered by that.
	if got := c.alert(t, alert.Alertmanager, "CPUThrottlingHigh", "d"); !strings.Contains(got, "may not be why the alert fires") {
		t.Errorf("another matter:\n%s", got)
	}
	for i := range maxPointers + 2 {
		if got := c.alert(t, alert.PagerDuty, "KubePodNotReady", fmt.Sprintf("p-%d", i)); got == "" {
			t.Error("an incident without a note")
		}
	}
}

// The same path as the command, with the real engine and an API server.
func TestAlertCommandWithAGroup(t *testing.T) {
	isolateAlertEnv(t)
	t.Setenv("KUBETECTIVE_CLUSTER_ID", "prod-eu")
	var ws []workload
	for _, n := range []string{"orders", "billing"} {
		ws = append(ws, notReady(n, nil, corev1.EnvVar{Name: "DB_URL", Value: "postgres://db:8080"}))
	}
	kubeconfig := apiServer(t, append(ws, brokenImage("db"), healthy("shop"))...)
	var alerts []string
	for _, a := range [][2]string{{"KubeDeploymentReplicasMismatch", "orders"}, {"KubeDeploymentReplicasMismatch", "billing"}, {"CheckoutErrorRate", "billing"}, {"KubeDeploymentReplicasMismatch", "db"}, {"HighLatency", "shop"}} {
		alerts = append(alerts, fmt.Sprintf(`{"status":"firing","labels":{"alertname":%q,"namespace":"prod","deployment":%q}}`, a[0], a[1]))
	}
	file := filepath.Join(t.TempDir(), "alert.json")
	if err := os.WriteFile(file, []byte(`{"alerts":[`+strings.Join(alerts, ",")+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := newAlertCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"alertmanager", "--file", file, "--kubeconfig", kubeconfig}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run()
	if testing.Verbose() {
		fmt.Println(out)
	}
	for _, want := range []string{"5 alerts are firing for 4 targets. The causes below explain 3 of them, and maybe 1 more.\n", ": service/prod/db is down\nBehind it is deployment/prod/db: Image pull failure",
		"  - CheckoutErrorRate on deployment/prod/billing: the meaning of this alert is not known\n", "Not explained (1):\n  - HighLatency on deployment/prod/shop: no Kubernetes fault was found\n", "Report about the first target:"} {
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("%v, text misses %q:\n%s", err, want, out)
		}
	}
	var res api.InvestigationResult
	out, err = run("--format=json")
	if jerr := json.Unmarshal([]byte(out), &res); err != nil || jerr != nil || res.Incident.Target.Name != "orders" || res.AlertGroup == nil || len(res.AlertGroup.Causes) != 1 || len(res.AlertGroup.Causes[0].Explains) != 3 {
		t.Errorf("json: %v %v\n%s", err, jerr, out)
	}
	if out, err = run("--format=markdown"); err != nil || !strings.HasPrefix(out, "## ALERTS\n") || !strings.Contains(out, "\n## INCIDENT: ") {
		t.Errorf("markdown: %v\n%s", err, out)
	}
	var code *exitError
	if _, err = run("--exit-code"); !errors.As(err, &code) || code.code != exitVerdict {
		t.Errorf("exit code: %v", err)
	}
}

package alert

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

func TestParsePagerDuty(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		want    model.ResourceRef
		wantErr error
	}{
		{
			name: "v2 webhook firehose - title carries pod",
			body: `{
				"event": "incident.triggered",
				"data": {
					"incident": {
						"id": "P123456",
						"title": "[P1] pod checkout-7f84c9 CrashLoopBackOff",
						"trigger_summary_data": {"subject": "CrashLoopBackOff"}
					},
					"service": {"summary": "kubernetes"}
				}
			}`,
			want: model.ResourceRef{Kind: "pod", Name: "checkout-7f84c9"},
		},
		{
			name: "v2 webhook - deployment slash form in title",
			body: `{
				"event": "incident.triggered",
				"data": {"incident": {"title": "deployment/checkout down", "impacted_services": [{"summary": "orders"}]}}
			}`,
			want: model.ResourceRef{Kind: "deployment", Name: "checkout"},
		},
		{
			name: "events API v2 - k8s details fields",
			body: `{
				"event": {
					"id": "evt_1",
					"data": {"details": {"pod": "checkout-7f84c9", "namespace": "production"}}
				}
			}`,
			want: model.ResourceRef{Kind: "pod", Namespace: "production", Name: "checkout-7f84c9"},
		},
		{
			name:    "no target anywhere",
			body:    `{"event": "incident.triggered", "data": {"incident": {"title": "checkout is slow"}}}`,
			wantErr: ErrNoTarget,
		},
		{
			name:    "older webhook, resolved",
			body:    `{"event": "incident.resolved", "data": {"incident": {"title": "pod checkout-7f84c9 CrashLoopBackOff"}}}`,
			wantErr: ErrNotFiring,
		},
		{
			name:    "not json",
			body:    `not json`,
			wantErr: errors.New("pagerduty payload"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Parse(PagerDuty, []byte(tc.body))
			if tc.wantErr != nil {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr.Error()) {
					t.Fatalf("Parse error = %v, want containing %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if p.Target != tc.want {
				t.Errorf("Target = %+v, want %+v", p.Target, tc.want)
			}
		})
	}
}

func TestParseGrafana(t *testing.T) {
	cases := []struct {
		name string
		body string
		want model.ResourceRef
	}{
		{
			name: "legacy - evalMatches tags",
			body: `{
				"title": "[Alerting] High CPU on checkout",
				"state": "alerting",
				"evalMatches": [
					{"tags": {"kubernetes_namespace_name": "production", "kubernetes_pod_name": "checkout-7f84c9"}, "value": 91.2}
				]
			}`,
			want: model.ResourceRef{Kind: "pod", Namespace: "production", Name: "checkout-7f84c9"},
		},
		{
			name: "legacy - bare pod label",
			body: `{
				"title": "OOMKilled",
				"state": "alerting",
				"evalMatches": [{"tags": {"pod": "payments"}, "value": 1}]
			}`,
			want: model.ResourceRef{Kind: "pod", Name: "payments"},
		},
		{
			name: "unified - alerts labels, deployment",
			body: `{
				"title": "[FIRING:2] workers down",
				"state": "alerting",
				"ruleId": "abc123",
				"alerts": [
					{"status": "firing", "labels": {"kubernetes_namespace_name": "prod", "kubernetes_deployment_name": "queue"}}
				]
			}`,
			want: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "queue"},
		},
		{
			name: "unified - only namespace label",
			body: `{
				"state": "alerting",
				"alerts": [{"labels": {"namespace": "payments"}}]
			}`,
			want: model.ResourceRef{Kind: "namespace", Namespace: "payments", Name: "payments"},
		},
		{
			name: "title fallback",
			body: `{"title": "investigate deployment/checkout now", "state": "alerting"}`,
			want: model.ResourceRef{Kind: "deployment", Name: "checkout"},
		},
		{
			name: "conservative bare fallback - hyphenated name",
			body: `{"state": "alerting", "message": "storefront-7f9c2 is failing"}`,
			want: model.ResourceRef{Kind: "pod", Name: "storefront-7f9c2"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Parse(Grafana, []byte(tc.body))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if p.Target != tc.want {
				t.Errorf("Target = %+v, want %+v", p.Target, tc.want)
			}
		})
	}
}

func TestParseGrafanaDegradesWithoutTarget(t *testing.T) {
	p, err := Parse(Grafana, []byte(`{"state": "alerting", "message": "the storefront is failing"}`))
	if p != nil {
		t.Fatalf("Parse payload = %+v, want nil", p)
	}
	if !errors.Is(err, ErrNoTarget) {
		t.Fatalf("error = %v, want ErrNoTarget (prose must not be guessed)", err)
	}
}

func TestParseGrafanaNotFiring(t *testing.T) {
	cases := []struct {
		body string
		want error
	}{
		{`{"state": "ok"}`, ErrNotFiring},
		{`{"state": "ok", "title": "[OK] pod checkout-7f84c9"}`, ErrNotFiring},
		{`{"state": "ok", "alerts": [{"status": "resolved", "labels": {"pod": "a"}}]}`, ErrNotFiring},
		{`{"state": "alerting"}`, ErrNoTarget},
		{`{"state": "alerting", "alerts": [{"status": "firing", "labels": {"alertname": "X"}}]}`, ErrNoTarget},
	}
	for _, c := range cases {
		if p, err := Parse(Grafana, []byte(c.body)); p != nil || !errors.Is(err, c.want) {
			t.Errorf("%s: got %+v, %v, want %v", c.body, p, err, c.want)
		}
	}
}

func TestParseSlack(t *testing.T) {
	p, err := Parse(Slack, []byte(`{
		"token": "xoxb-test",
		"user_name": "alice",
		"command": "/kubetective",
		"text": "deployment/checkout since=2h"
	}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if p.Target != (model.ResourceRef{Kind: "deployment", Name: "checkout"}) {
		t.Errorf("Target = %+v, want deployment/checkout", p.Target)
	}
	if p.Window != 2*time.Hour {
		t.Errorf("Window = %v, want 2h", p.Window)
	}
	if _, err := Parse(Slack, []byte(`{"text": "no since here"}`)); err == nil {
		t.Error("got target for text with no workload, want ErrNoTarget")
	}
	if p, err := Parse(Slack, []byte(`{"text": "checkout"}`)); err != nil {
		t.Errorf("single-token command must parse, got: %v", err)
	} else if p.Target != (model.ResourceRef{Kind: "pod", Name: "checkout"}) {
		t.Errorf("Target = %+v, want pod/checkout", p.Target)
	}
	if _, err := Parse(Slack, []byte(`{}`)); err == nil {
		t.Error("empty payload parsed, want error")
	}
}

func TestParseUnknownKind(t *testing.T) {
	if _, err := Parse(Kind("email"), []byte(`{}`)); err == nil {
		t.Fatal("unknown kind must error")
	}
}

// Slack and PagerDuty text can carry the namespace. Without it the target had
// an empty namespace and the lookup failed ("get deployment /checkout").
func TestTextTargetNamespace(t *testing.T) {
	cases := []struct {
		kind Kind
		body string
		want model.ResourceRef
	}{
		{Slack, `{"text":"deployment/checkout namespace=prod since=15m"}`, model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
		{Slack, `{"text":"deployment/checkout -n prod"}`, model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
		{Slack, `{"text":"deployment/prod/checkout"}`, model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
		{PagerDuty, `{"event":"incident.triggered","data":{"incident":{"title":"OOMKilled deployment/prod/checkout"}}}`, model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
		{PagerDuty, `{"event":"incident.triggered","data":{"incident":{"title":"deployment checkout in namespace prod is OOMKilled"}}}`, model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}},
	}
	for _, c := range cases {
		p, err := Parse(c.kind, []byte(c.body))
		if err != nil {
			t.Errorf("%s %s: %v", c.kind, c.body, err)
			continue
		}
		if p.Target != c.want {
			t.Errorf("%s %s: target = %+v, want %+v", c.kind, c.body, p.Target, c.want)
		}
	}
}

func TestParseAlertmanager(t *testing.T) {
	// group is a version 4 payload around the given alerts.
	group := func(alerts string) string {
		return `{"version":"4","groupKey":"{}:{alertname=\"X\"}","truncatedAlerts":0,"status":"firing","receiver":"kt",
			"groupLabels":{},"commonLabels":{},"commonAnnotations":{},"externalURL":"http://am:9093","alerts":[` + alerts + `]}`
	}
	cases := []struct {
		name, alerts string
		want         model.ResourceRef
		alert        string
		err          error
	}{
		{"first is resolved",
			`{"status":"resolved","labels":{"alertname":"Old","namespace":"prod","pod":"old-1"}},
			 {"status":"firing","labels":{"alertname":"New","namespace":"prod","pod":"new-1"},"annotations":{"summary":"s"}}`,
			model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "new-1"}, "New", nil},
		{"exported labels are the subject",
			`{"status":"firing","labels":{"alertname":"X","namespace":"monitoring","pod":"exporter-1","exported_namespace":"prod","exported_pod":"checkout-1"}}`,
			model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "checkout-1"}, "X", nil},
		{"pod is the exporter, deployment the subject",
			`{"status":"firing","labels":{"alertname":"X","namespace":"monitoring","pod":"exporter-1","exported_namespace":"prod","deployment":"checkout"}}`,
			model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}, "X", nil},
		{"pod is the exporter, only the namespace is known",
			`{"status":"firing","labels":{"alertname":"X","namespace":"monitoring","pod":"exporter-1","exported_namespace":"prod"}}`,
			model.ResourceRef{Kind: "namespace", Namespace: "prod", Name: "prod"}, "X", nil},
		{"kube-prometheus-stack, honorLabels",
			`{"status":"firing","labels":{"alertname":"KubeDeploymentReplicasMismatch","namespace":"prod","deployment":"checkout","container":"kube-state-metrics","pod":"kps-kube-state-metrics-5d9-x"}}`,
			model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}, "KubeDeploymentReplicasMismatch", nil},
		{"kube-state-metrics itself crashes",
			`{"status":"firing","labels":{"alertname":"KubePodCrashLooping","namespace":"monitoring","pod":"kube-state-metrics-5d9-x"}}`,
			model.ResourceRef{Kind: "pod", Namespace: "monitoring", Name: "kube-state-metrics-5d9-x"}, "KubePodCrashLooping", nil},
		{"workload before namespace",
			`{"status":"firing","labels":{"alertname":"Quota","namespace":"prod"}},
			 {"status":"firing","labels":{"alertname":"Down","namespace":"shop","deployment":"cart"}},
			 {"status":"firing","labels":{"alertname":"Later","namespace":"shop","deployment":"other"}}`,
			model.ResourceRef{Kind: "deployment", Namespace: "shop", Name: "cart"}, "Down", nil},
		{"alert without a target first",
			`{"status":"firing","labels":{"alertname":"Watchdog"}},{"status":"firing","labels":{"alertname":"Down","namespace":"shop","pod":"a"}}`,
			model.ResourceRef{Kind: "pod", Namespace: "shop", Name: "a"}, "Down", nil},
		{"daemonset",
			`{"status":"firing","labels":{"alertname":"Stuck","namespace":"kube-system","daemonset":"cilium"}}`,
			model.ResourceRef{Kind: "daemonset", Namespace: "kube-system", Name: "cilium"}, "Stuck", nil},
		{"failed job from kube-state-metrics, job is the scrape job",
			`{"status":"firing","labels":{"alertname":"KubeJobFailed","namespace":"prod","job":"kube-state-metrics","job_name":"backup-2931","pod":"kps-kube-state-metrics-5d9-x"}}`,
			model.ResourceRef{Kind: "job", Namespace: "prod", Name: "backup-2931"}, "KubeJobFailed", nil},
		{"cronjob",
			`{"status":"firing","labels":{"alertname":"Late","namespace":"prod","job":"kube-state-metrics","cronjob":"backup"}}`,
			model.ResourceRef{Kind: "cronjob", Namespace: "prod", Name: "backup"}, "Late", nil},
		{"all resolved",
			`{"status":"resolved","labels":{"namespace":"prod","pod":"a"}},{"status":"resolved","labels":{"namespace":"prod","pod":"b"}}`,
			model.ResourceRef{}, "", ErrNotFiring},
		{"no target", `{"status":"firing","labels":{"alertname":"Watchdog"}}`, model.ResourceRef{}, "", ErrNoTarget},
		{"labels missing", `{"status":"firing"}`, model.ResourceRef{}, "", ErrNoTarget},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := Parse(Alertmanager, []byte(group(c.alerts)))
			if c.err != nil {
				if !errors.Is(err, c.err) {
					t.Fatalf("error = %v, want %v", err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.Target != c.want || p.AlertName != c.alert {
				t.Errorf("got %+v from %q, want %+v from %q", p.Target, p.AlertName, c.want, c.alert)
			}
		})
	}
	for _, body := range []string{`{}`, `{"alerts":[]}`, `[]`, ``} {
		if _, err := Parse(Alertmanager, []byte(body)); err == nil || errors.Is(err, ErrNotFiring) {
			t.Errorf("%q: error = %v, want a format error", body, err)
		}
	}
}

func TestParsePagerDutyV3(t *testing.T) {
	event := func(typ, data string) []byte {
		return []byte(`{"event":{"id":"01BX","event_type":"` + typ + `","resource_type":"incident","occurred_at":"2026-10-02T18:45:22Z",
			"agent":{"id":"PLH1","type":"user_reference"},"client":null,"data":` + data + `}}`)
	}
	incident := `{"id":"Q1ABC","type":"incident","self":"https://api.pagerduty.com/incidents/Q1ABC","number":7,"status":"triggered",
		"title":"Deployment checkout in namespace prod is down","service":{"id":"P1","summary":"Shop"},"assignees":[],"urgency":"high"}`

	p, err := Parse(PagerDuty, event("incident.triggered", incident))
	if err != nil {
		t.Fatal(err)
	}
	if want := (model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}); p.Target != want || p.SourceID != "Q1ABC" || p.AlertName == "" {
		t.Errorf("payload = %+v, want target %+v of incident Q1ABC", p, want)
	}
	// Our own note arrives as incident.annotated. Answering it would loop.
	note := `{"incident":{"id":"Q1ABC","type":"incident_reference","summary":"pod/prod/a"},"id":"PN1","content":"KubeTective: pod/prod/a","trimmed":false,"type":"incident_note"}`
	for typ, data := range map[string]string{
		"incident.annotated": note, "incident.acknowledged": incident, "incident.resolved": incident,
		"pagey.ping": `{"message":"Hello from your friend Pagey!","type":"ping"}`,
	} {
		if _, err := Parse(PagerDuty, event(typ, data)); !errors.Is(err, ErrNotFiring) {
			t.Errorf("%s: error = %v, want ErrNotFiring", typ, err)
		}
	}
}

// "workload" is a label, not a kind the collector knows.
func TestPagerDutyWorkloadDetail(t *testing.T) {
	p, err := Parse(PagerDuty, []byte(`{"event":{"id":"e","data":{"details":{"workload":"checkout","namespace":"prod"}}}}`))
	if want := (model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "checkout"}); err != nil || p.Target != want {
		t.Errorf("got %+v, %v, want %+v", p, err, want)
	}
}

// The legacy webhook sends ruleId as a number.
func TestGrafanaLegacyNumericRuleID(t *testing.T) {
	p, err := Parse(Grafana, []byte(`{"dashboardId":1,"evalMatches":[{"value":1,"metric":"c","tags":{"namespace":"prod","pod":"a"}}],
		"orgId":1,"panelId":2,"ruleId":1,"ruleName":"Panel alert","state":"alerting","title":"[Alerting] Panel alert"}`))
	if want := (model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "a"}); err != nil || p.Target != want || p.AlertName != "Panel alert" {
		t.Errorf("got %+v, %v, want %+v", p, err, want)
	}
}

// A title is prose. A wrong guess ends as a useless note on the incident.
func TestTitleProseIsNotATarget(t *testing.T) {
	for _, title := range []string{
		"pod is crashing", "HTTP 503 service unavailable", "pod not ready", "High 5xx rate", "disk above 90 percent", "Pod in CrashLoopBackOff",
	} {
		body := `{"event":{"event_type":"incident.triggered","data":{"id":"Q1","title":"` + title + `"}}}`
		if p, err := Parse(PagerDuty, []byte(body)); !errors.Is(err, ErrNoTarget) {
			t.Errorf("%q: got %+v, %v, want ErrNoTarget", title, p, err)
		}
	}
	for title, want := range map[string]model.ResourceRef{
		"pod is crashing: pod checkout-1": {Kind: "pod", Name: "checkout-1"},
		"Deployment checkout-api is down": {Kind: "deployment", Name: "checkout-api"},
		"Pod/prod/checkout-1 OOMKilled":   {Kind: "pod", Namespace: "prod", Name: "checkout-1"},
	} {
		body := `{"event":{"event_type":"incident.triggered","data":{"id":"Q1","title":"` + title + `"}}}`
		if p, err := Parse(PagerDuty, []byte(body)); err != nil || p.Target != want {
			t.Errorf("%q: got %+v, %v, want %+v", title, p, err, want)
		}
	}
}

func TestSlackCommandEdges(t *testing.T) {
	for _, text := range []string{"<!channel>", "since=2h", "../secrets", "UPPER", "-n", ""} {
		if p, err := Parse(Slack, []byte(`{"user_name":"a","text":"`+text+`"}`)); !errors.Is(err, ErrNoTarget) {
			t.Errorf("%q: got %+v, %v, want ErrNoTarget", text, p, err)
		}
	}
	p, err := Parse(Slack, []byte(`{"user_name":"a","text":"pod/prod/a since=1d"}`))
	if err != nil || p.Window != 24*time.Hour {
		t.Errorf("since=1d: got %+v, %v", p, err)
	}
}

package alert

import (
	"strings"
	"testing"
)

func TestFiringNamesTheAlert(t *testing.T) {
	cases := []struct {
		kind       Kind
		body, want string
	}{
		{Alertmanager, `{"alerts":[{"status":"firing","labels":{"alertname":"HighLatency","namespace":"prod","deployment":"checkout"}}]}`, "HighLatency"},
		{Alertmanager, `{"alerts":[{"status":"firing","labels":{"namespace":"prod","deployment":"checkout"}}]}`, ""},
		{Grafana, `{"title":"[FIRING:1] x","state":"alerting","alerts":[{"status":"firing","labels":{"alertname":"High latency","namespace":"prod","pod":"a-1"}}]}`, "High latency"},
		{PagerDuty, `{"event":{"event_type":"incident.triggered","data":{"id":"Q1","title":"[FIRING:1] HighLatency deployment/prod/checkout"}}}`, "FIRING:1 HighLatency deployment/prod/checkout"},
	}
	for _, c := range cases {
		p, err := Parse(c.kind, []byte(c.body))
		if err != nil {
			t.Fatal(err)
		}
		if f := p.Firing(); f == nil || f.Name != c.want || f.Provider != string(c.kind) {
			t.Errorf("%s: %+v, want %q", c.kind, f, c.want)
		}
	}
	p, err := Parse(Slack, []byte(`{"text":"deployment/checkout"}`))
	if err != nil || p.Firing() != nil {
		t.Errorf("a command is not an alert: %+v, %v", p.Firing(), err)
	}
}

func TestDisplayName(t *testing.T) {
	for in, want := range map[string]string{
		"KubePodCrashLooping":                         "KubePodCrashLooping",
		"ThanosQueryHttpRequestQueryErrorRateHighest": "ThanosQueryHttpRequestQueryErrorRateHighest", // long, and not a key
		"CPU > 90% für Köln (p99.9)":                  "CPU > 90% für Köln (p99.9)",
		"down <!channel> <@U123> @here":               "down channel U123 here",
		"[click](https://evil.example/x) now":         "click ( url now", // the scrubber took the bracket
		"go to www.evil.example now":                  "go to www evil example now",
		"<https://evil.example|ok>":                   "url",
		"a```\n# b\x1b[31m\u202e\u200bc":              "a b 31m c",
		"token=hunter2hunter2":                        "token= redacted",
	} {
		if got := displayName(in); got != want {
			t.Errorf("displayName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := []rune(displayName(strings.Repeat("ä ", 500))); len(got) > maxAlertName {
		t.Errorf("%d runes", len(got))
	}
}

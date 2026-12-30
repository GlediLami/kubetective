package alert

import (
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/model"
)

const groupOf5 = `{"version":"4","truncatedAlerts":7,"alerts":[
 {"status":"firing","labels":{"alertname":"KubeNamespaceQuota","namespace":"prod"}},
 {"status":"firing","labels":{"alertname":"KubePodNotReady","namespace":"prod","pod":"a-1"}},
 {"status":"firing","labels":{"alertname":"KubePodNotReady","namespace":"prod","pod":"a-1","container":"x"}},
 {"status":"resolved","labels":{"alertname":"KubePodNotReady","namespace":"prod","pod":"gone"}},
 {"status":"firing","labels":{"alertname":"KubeDeploymentReplicasMismatch","namespace":"prod","deployment":"b"}},
 {"status":"firing","labels":{"alertname":"Watchdog"}}]}`

func targetsOf(p *Payload) string {
	var out []string
	for _, t := range p.Targets() {
		out = append(out, t.String())
	}
	return strings.Join(out, " ")
}

func TestEveryAlertOfAGroup(t *testing.T) {
	for _, kind := range []Kind{Alertmanager, Grafana} {
		p, err := Parse(kind, []byte(groupOf5))
		if err != nil {
			t.Fatal(err)
		}
		if got := targetsOf(p); got != "pod/prod/a-1 deployment/prod/b namespace/prod" || len(p.Alerts) != 4 || p.Truncated != 7 {
			t.Errorf("%s: targets %s, alerts %v, truncated %d", kind, got, p.Alerts, p.Truncated)
		}
		if p.Target.Name != "a-1" || p.AlertName != "KubePodNotReady" {
			t.Errorf("%s: the first one is %s %s", kind, p.Target, p.AlertName)
		}
		if !p.Without(func(a Single) bool { return a.Target == model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "a-1"} }) {
			t.Errorf("%s: nothing is left", kind)
		}
		if got := targetsOf(p); got != "deployment/prod/b namespace/prod" || p.Before != 1 || p.AlertName != "KubeDeploymentReplicasMismatch" || p.Target.Name != "b" {
			t.Errorf("%s: after Without: %s, before %d, %s %s", kind, got, p.Before, p.AlertName, p.Target)
		}
	}
}

// Several series of a rule can have one name and target.
func TestSeverityAndStartOfAnAlert(t *testing.T) {
	one := func(severity, since string) string {
		return `{"status":"firing","startsAt":"` + since + `","labels":{"alertname":"X","severity":"` + severity + `","namespace":"prod","pod":"a"}}`
	}
	p, err := Parse(Alertmanager, []byte(`{"alerts":[`+one("Warning", "2026-10-01T12:00:00Z")+","+one("critical", "2026-10-01T11:00:00Z")+","+one("info", "nonsense")+`]}`))
	if err != nil || len(p.Alerts) != 1 || p.Alerts[0].Severity != "critical" || p.Alerts[0].Since.Hour() != 12 {
		t.Errorf("%v %+v", err, p)
	}
	for _, tt := range []struct {
		now    string
		before []string
		want   bool
	}{{"critical", []string{"warning"}, true}, {"warning", []string{"critical"}, false}, {"warning", nil, true}, {"", []string{"info"}, false}, {"p1", []string{"critical"}, true}, {"p1", []string{"critical", "p1"}, false}} {
		if got := Higher(tt.now, tt.before...); got != tt.want {
			t.Errorf("%q after %q: %v", tt.now, tt.before, got)
		}
	}
}

func TestTargetsWithoutAGroup(t *testing.T) {
	p, err := Parse(Slack, []byte(`{"text":"deployment/checkout ns=prod"}`))
	if err != nil || targetsOf(p) != "deployment/prod/checkout" {
		t.Errorf("%v %v", p, err)
	}
	// The labels name nothing, and the title does.
	p, err = Parse(Grafana, []byte(`{"title":"deployment/web in namespace prod is down","alerts":[{"status":"firing","labels":{"alertname":"X"}}]}`))
	if err != nil || targetsOf(p) != "deployment/prod/web" {
		t.Errorf("%v %v", p, err)
	}
}

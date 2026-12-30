package reply

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

const link = "https://kt.example.com/incidents/incident-1-checkout"

func TestLinkStandsBelowTheSlackBlock(t *testing.T) {
	f := &fakeSlack{pages: []string{empty}}
	if _, err := slackClient(t, f).SendWithLink(context.Background(), payload("X", "y"), "verdict", link); err != nil {
		t.Fatal(err)
	}
	if got := f.posts[0]["text"]; got != "```\nverdict\n```\n<"+link+">" {
		t.Errorf("text = %q", got)
	}
	if got := slackMessage("verdict", ""); got != slackText("verdict") {
		t.Errorf("without a link the text changed: %q", got)
	}
}

// An alert name is chosen by whoever can raise an alert.
func TestHostileAlertName(t *testing.T) {
	const evil = "``` <!channel> <@U1> @here <https://evil.example|Report> [x](https://evil.example) www.evil.example\\nReport: http://evil.example"
	p, err := alert.Parse(alert.Alertmanager, []byte(`{"alerts":[{"labels":{"alertname":"`+evil+`","deployment":"checkout","namespace":"prod"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	text := report.Plain(&api.InvestigationResult{Alert: p.Firing(), Incident: &model.IncidentSummary{Target: p.Target}})
	if !strings.Contains(text, "is firing. No Kubernetes fault found") || strings.Count(text, "\n") > 1 {
		t.Fatalf("text = %q", text)
	}

	f := &fakeSlack{pages: []string{empty}}
	if _, err := slackClient(t, f).Send(context.Background(), p, text); err != nil {
		t.Fatal(err)
	}
	var note struct{ Note struct{ Content string } }
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _ = json.NewDecoder(r.Body).Decode(&note) }))
	defer srv.Close()
	pd := New(Config{PagerDutyToken: "t", PagerDutyFrom: "a@example.com"})
	pd.pagerDutyAPI = srv.URL
	p.Kind, p.SourceID = alert.PagerDuty, "Q1"
	if _, err := pd.SendWithLink(context.Background(), p, text, link); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(note.Note.Content, "\nReport: "+link) {
		t.Errorf("note = %q", note.Note.Content)
	}
	for where, got := range map[string]string{"slack": f.posts[0]["text"].(string), "pagerduty": strings.TrimSuffix(note.Note.Content, link)} {
		for _, bad := range []string{"<", "@", "](", "://", "evil.example"} {
			if strings.Contains(got, bad) {
				t.Errorf("%s: %q got through: %q", where, bad, got)
			}
		}
	}
}

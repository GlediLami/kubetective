package reply

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/server"
)

const found = `{"ok":true,"messages":[{"ts":"1.1","text":"X y"}]}`

func TestNoWaitForTheThreadWhileStopping(t *testing.T) {
	stopping := make(chan struct{})
	ctx := alert.WithStopping(context.Background(), stopping)
	f := &fakeSlack{pages: []string{found}}
	if where, err := slackClient(t, f).Send(ctx, payload("X", "y"), "v"); err != nil || where != "slack thread" {
		t.Errorf("before: %q, %v", where, err)
	}
	// It begins to stop while the answer waits for the message.
	f = &fakeSlack{pages: []string{empty}}
	c := slackClient(t, f)
	c.retryWait = time.Hour
	time.AfterFunc(30*time.Millisecond, func() { close(stopping) })
	where, err := c.Send(ctx, payload("X", "y"), "v")
	if err != nil || !strings.Contains(where, "the server stops") || len(f.posts) != 1 || f.posts[0]["thread_ts"] != nil || f.lookups != 1 {
		t.Errorf("while it waits: %q, %v, posts %v, %d lookups", where, err, f.posts, f.lookups)
	}
	f = &fakeSlack{pages: []string{found}}
	if where, err = slackClient(t, f).Send(ctx, payload("X", "y"), "v"); err != nil || f.lookups != 0 || len(f.posts) != 1 {
		t.Errorf("after: %q, %v, posts %v, %d lookups", where, err, f.posts, f.lookups)
	}
}

// Slack can also be slow to answer the lookup itself.
func TestNoWaitForASlowLookupWhileStopping(t *testing.T) {
	stopping, end := make(chan struct{}), make(chan struct{})
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "history") {
			close(stopping)
			<-end
			return
		}
		posts++
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	defer close(end)
	c := New(Config{SlackToken: token, SlackChannel: "C1"})
	c.slackAPI = srv.URL
	start := time.Now()
	if _, err := c.Send(alert.WithStopping(context.Background(), stopping), payload("X", "y"), "v"); err != nil || posts != 1 || time.Since(start) > 5*time.Second {
		t.Errorf("%d posts after %s, %v", posts, time.Since(start), err)
	}
}

// Ten alerts wait when the server stops, and their messages are not in Slack. With the
// real wait of 5 seconds only two of them were answered.
func TestAllWaitingAlertsAreAnsweredWhenTheServerStops(t *testing.T) {
	f := &fakeSlack{pages: []string{empty}}
	c := slackClient(t, f)
	c.retryWait = New(Config{}).retryWait
	a := &server.Alerts{Token: "t", Handle: func(ctx context.Context, p *alert.Payload) error {
		_, err := c.Send(ctx, p, p.Target.Name)
		return err
	}}
	a.Start(context.Background())
	h := (&server.REST{Alerts: a}).Handler()
	for i := range 10 {
		body := fmt.Sprintf(`{"alerts":[{"status":"firing","labels":{"alertname":"Storm%d","namespace":"prod","deployment":"w-%d"}}]}`, i, i)
		r := httptest.NewRequest(http.MethodPost, "/v1/alerts/alertmanager", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer t")
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != http.StatusAccepted {
			t.Fatalf("status %d", w.Code)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	a.Drain(ctx)
	if len(f.posts) != 10 || ctx.Err() != nil {
		t.Errorf("%d of 10 answered, %v", len(f.posts), ctx.Err())
	}
}

package reply

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/alert"
)

// Only an answer that went out, and got no reply, can be posted or not.
func TestAnswerWithoutAReceipt(t *testing.T) {
	for name, c := range map[string]struct {
		path   string // where Slack hangs
		unsure bool
	}{
		"while it posts":              {"/chat.postMessage", true},
		"while it looks for a thread": {"/conversations.history", false},
		"Slack says no":               {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			end := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == c.path {
					time.AfterFunc(20*time.Millisecond, stop)
					<-end
				} else if r.URL.Path == "/chat.postMessage" {
					w.WriteHeader(http.StatusInternalServerError)
				} else {
					_, _ = w.Write([]byte(`{"ok":true}`))
				}
			}))
			defer srv.Close()
			defer close(end)
			cl := New(Config{SlackToken: "t", SlackChannel: "C1"})
			cl.slackAPI, cl.retryWait = srv.URL, time.Millisecond
			_, err := cl.Send(ctx, &alert.Payload{Kind: alert.Alertmanager, AlertName: "Down"}, "text")
			if u := (alert.Unsure{}); err == nil || errors.As(err, &u) != c.unsure {
				t.Errorf("%v", err)
			}
		})
	}
	cl := New(Config{SlackToken: "t", SlackChannel: "C1"})
	cl.slackAPI = "http://127.0.0.1:1"
	if u, err := (alert.Unsure{}), cl.Post(context.Background(), "text"); err == nil || errors.As(err, &u) {
		t.Errorf("nothing was sent: %v", err)
	}
}

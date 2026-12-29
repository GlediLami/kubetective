package reply

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPost(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "chat.postMessage") || r.Header.Get("Authorization") != "Bearer xoxb-1" {
			t.Errorf("request %s %v", r.URL, r.Header)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	if err := New(Config{SlackToken: "xoxb-1"}).Post(context.Background(), "x"); err == nil {
		t.Error("a missing channel must be an error")
	}
	c := New(Config{SlackToken: "xoxb-1", SlackChannel: "C1"})
	c.slackAPI = srv.URL
	if err := c.Post(context.Background(), "broken <!channel>"); err != nil {
		t.Fatal(err)
	}
	if text, _ := got["text"].(string); got["channel"] != "C1" || !strings.Contains(text, "broken") || strings.Contains(text, "<!channel>") {
		t.Errorf("sent %v", got)
	}
	if _, thread := got["thread_ts"]; thread {
		t.Error("a scan is not a reply")
	}
}

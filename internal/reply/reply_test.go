package reply

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
)

const token = "xoxb-very-secret"

// fakeSlack answers conversations.history with one page per call (the last one
// repeats) and records what is posted.
type fakeSlack struct {
	pages   []string
	lookups int
	posts   []map[string]any
	post    string // answer to chat.postMessage
	t       *testing.T
}

func (f *fakeSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if got := r.Header.Get("Authorization"); got != "Bearer "+token {
		f.t.Errorf("Authorization = %q", got)
	}
	switch r.URL.Path {
	case "/conversations.history":
		q := r.URL.Query()
		if q.Get("channel") != "C1" || q.Get("oldest") == "" || strings.Contains(r.URL.String(), token) {
			f.t.Errorf("history query = %s", r.URL)
		}
		page := f.pages[min(f.lookups, len(f.pages)-1)]
		f.lookups++
		io.WriteString(w, page)
	case "/chat.postMessage":
		var m map[string]any
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			f.t.Error(err)
		}
		f.posts = append(f.posts, m)
		if f.post == "" {
			f.post = `{"ok":true}`
		}
		io.WriteString(w, f.post)
	default:
		f.t.Errorf("unexpected call %s", r.URL)
	}
}

func slackClient(t *testing.T, f *fakeSlack) *Client {
	f.t = t
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c := New(Config{SlackToken: token, SlackChannel: "C1"})
	c.slackAPI, c.retryWait = srv.URL, time.Millisecond
	return c
}

func payload(name, target string) *alert.Payload {
	return &alert.Payload{Kind: alert.Alertmanager, AlertName: name, Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: target}}
}

const empty = `{"ok":true,"messages":[]}`

func TestSlackThreadFoundOnRetry(t *testing.T) {
	f := &fakeSlack{pages: []string{empty, `{"ok":true,"messages":[{"ts":"9.9","text":"lunch?"},{"ts":"1.1","text":"","attachments":[{"title":"[FIRING:1] CrashLoop checkout"}]}]}`}}
	where, err := slackClient(t, f).Send(context.Background(), payload("CrashLoop", "checkout"), "verdict")
	if err != nil || where != "slack thread" {
		t.Fatalf("Send = %q, %v", where, err)
	}
	if f.lookups != 2 || len(f.posts) != 1 || f.posts[0]["thread_ts"] != "1.1" || f.posts[0]["channel"] != "C1" {
		t.Errorf("lookups = %d, posts = %v", f.lookups, f.posts)
	}
}

func TestSlackThreadChoice(t *testing.T) {
	cases := []struct {
		name, alert, target, messages, want string
	}{
		{"target before newer message", "CrashLoop", "checkout",
			`{"ts":"3","text":"CrashLoop orders"},{"ts":"2","text":"CrashLoop checkout"},{"ts":"1","text":"CrashLoop checkout"}`, "2"},
		{"newest without target", "CrashLoop", "checkout",
			`{"ts":"3","text":"other checkout"},{"ts":"2","text":"CrashLoop"},{"ts":"1","text":"CrashLoop"}`, "2"},
		{"api is not api-gateway", "CrashLoop", "api",
			`{"ts":"2","text":"CrashLoop api-gateway"},{"ts":"1","text":"CrashLoop (api)"}`, "1"},
		{"pod name names its deployment", "CrashLoop", "checkout",
			`{"ts":"2","text":"CrashLoop orders-1"},{"ts":"1","text":"CrashLoop checkout-7f84c9-x2x"}`, "1"},
		{"longer alert name", "HighCPU", "checkout",
			`{"ts":"2","text":"HighCPUThrottling checkout"},{"ts":"1","text":"*HighCPU* orders"}`, "1"},
		{"escaped by Slack and JSON", `CPU > 90% on "a/b" für Köln`, "checkout",
			`{"ts":"1","text":"CPU &gt; 90% on \"a\/b\" f\u00fcr K\u00f6ln"}`, "1"},
		{"in blocks", "CrashLoop", "checkout",
			`{"ts":"1","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"CrashLoop"}}]}`, "1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeSlack{pages: []string{`{"ok":true,"messages":[` + c.messages + `]}`}}
			if _, err := slackClient(t, f).Send(context.Background(), payload(c.alert, c.target), "v"); err != nil {
				t.Fatal(err)
			}
			if got := f.posts[0]["thread_ts"]; got != c.want {
				t.Errorf("thread_ts = %v, want %s", got, c.want)
			}
		})
	}
}

func TestSlackChannelWhenNotFound(t *testing.T) {
	f := &fakeSlack{pages: []string{empty}}
	where, err := slackClient(t, f).Send(context.Background(), payload("CrashLoop", "checkout"), "v")
	if err != nil || !strings.Contains(where, "not found") {
		t.Fatalf("Send = %q, %v", where, err)
	}
	if _, threaded := f.posts[0]["thread_ts"]; threaded || f.lookups != 3 {
		t.Errorf("lookups = %d, post = %v", f.lookups, f.posts[0])
	}
}

func TestSlackErrors(t *testing.T) {
	f := &fakeSlack{pages: []string{empty}, post: `{"ok":false,"error":"missing_scope"}`}
	if _, err := slackClient(t, f).Send(context.Background(), payload("X", "y"), "v"); err == nil || !strings.Contains(err.Error(), "missing_scope") {
		t.Errorf("post: err = %v, want missing_scope", err)
	}
	// Without the right to read the channel, the verdict still gets out, and the
	// reason it is not in the thread is named.
	f = &fakeSlack{pages: []string{`{"ok":false,"error":"missing_scope"}`}}
	where, err := slackClient(t, f).Send(context.Background(), payload("X", "y"), "v")
	if err != nil || len(f.posts) != 1 || !strings.Contains(where, "missing_scope") {
		t.Errorf("history: where = %q, err = %v, posts = %d", where, err, len(f.posts))
	}
	f = &fakeSlack{pages: []string{empty}}
	c := slackClient(t, f)
	c.retryWait = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Send(ctx, payload("X", "y"), "v"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled wait: err = %v", err)
	}
}

// roundTrip replaces the network.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(code int, header http.Header, body string) *http.Response {
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func TestResponseURLHosts(t *testing.T) {
	c := New(Config{SlackToken: token, SlackChannel: "C1"})
	var calls []*http.Request
	c.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r)
		return answer(200, nil, "ok"), nil
	})
	send := func(u string) error {
		_, err := c.Send(context.Background(), &alert.Payload{Kind: alert.Slack, ResponseURL: u}, "v")
		return err
	}
	for _, u := range []string{
		"http://hooks.slack.com/commands/SECRET",
		"https://evil.test/commands/SECRET",
		"https://hooks.slack.com.evil.test/SECRET",
		"https://hooks.slack.com@evil.test/SECRET",
		"https://hooks.slack.com:443@evil.test/SECRET",
		"https://user:pw@hooks.slack.com/SECRET",
		"https://hooks.slack.com:8443/SECRET",
		"https://evil.test#hooks.slack.com/SECRET",
		"https://evil.test/https://hooks.slack.com/SECRET",
		`https://evil.test\@hooks.slack.com/SECRET`,
		"//hooks.slack.com/SECRET",
		"file:///etc/passwd?SECRET",
		"https://hooks.slack.com/%zzSECRET",
	} {
		err := send(u)
		if err == nil {
			t.Errorf("%s: accepted", u)
		} else if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("error leaks the URL: %v", err)
		}
	}
	if len(calls) != 0 {
		t.Fatalf("%d requests left", len(calls))
	}
	if err := send("https://hooks.slack.com/commands/T/1/SECRET"); err != nil || len(calls) != 1 {
		t.Fatalf("real URL: err = %v, %d calls", err, len(calls))
	}
	if h := calls[0].Header.Get("Authorization"); h != "" {
		t.Errorf("the bot token was sent to a response_url: %q", h)
	}
}

func TestRedirectsNotFollowedAndNoLeaks(t *testing.T) {
	const u = "https://hooks.slack.com/commands/SECRET"
	for name, rt := range map[string]roundTrip{
		"307": func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != "hooks.slack.com" {
				t.Errorf("followed a redirect to %s", r.URL.Host)
			}
			return answer(307, http.Header{"Location": {"https://evil.test/"}}, ""), nil
		},
		"404":     func(*http.Request) (*http.Response, error) { return answer(404, nil, "SECRET"), nil },
		"network": func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") },
	} {
		c := New(Config{})
		c.HTTP.Transport = rt
		_, err := c.Send(context.Background(), &alert.Payload{Kind: alert.Slack, ResponseURL: u}, "v")
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: error leaks: %v", name, err)
		}
	}
	// An unusable token must not be printed either.
	c := New(Config{SlackToken: token + "\n", SlackChannel: "C1"})
	c.slackAPI = "http://127.0.0.1:0"
	_, err := c.Send(context.Background(), payload("X", "y"), "v")
	if err == nil || strings.Contains(err.Error(), token) {
		t.Errorf("err = %v, want an error without the token", err)
	}
}

func TestSlackText(t *testing.T) {
	got := slackText("<!channel> <@U1> a & b ```\n*x*")
	if strings.ContainsAny(got, "<>") || !strings.Contains(got, "&lt;!channel&gt;") || !strings.Contains(got, "a &amp; b") {
		t.Errorf("not escaped: %q", got)
	}
	if strings.Count(got, "```") != 2 || !strings.HasPrefix(got, "```") || !strings.HasSuffix(got, "```") {
		t.Errorf("the text can leave its block: %q", got)
	}
}

func TestPagerDutyNote(t *testing.T) {
	var reqs []*http.Request
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reqs, body = append(reqs, r), string(b)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	c := New(Config{PagerDutyToken: "pd-secret", PagerDutyFrom: "oncall@example.com", SlackToken: token, SlackChannel: "C1"})
	c.pagerDutyAPI, c.slackAPI = srv.URL, "http://127.0.0.1:0"
	p := &alert.Payload{Kind: alert.PagerDuty, SourceID: "Q1ABC", Target: model.ResourceRef{Kind: "pod", Name: "a"}}

	where, err := c.Send(context.Background(), p, "OOMKilled")
	if err != nil || where != "pagerduty incident Q1ABC" {
		t.Fatalf("Send = %q, %v", where, err)
	}
	r := reqs[0]
	if r.Method != http.MethodPost || r.URL.Path != "/incidents/Q1ABC/notes" ||
		r.Header.Get("Authorization") != "Token token=pd-secret" || r.Header.Get("From") != "oncall@example.com" ||
		!strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		t.Errorf("request = %s %s %v", r.Method, r.URL.Path, r.Header)
	}
	if body != `{"note":{"content":"KubeTective: OOMKilled"}}` {
		t.Errorf("body = %s", body)
	}

	for _, id := range []string{"../users", "Q1/../x", "Q1?x=1", "Q1\n", "Q1%2f", strings.Repeat("a", 33)} {
		p.SourceID = id
		if _, err := c.Send(context.Background(), p, "v"); err == nil {
			t.Errorf("id %q accepted", id)
		}
	}
	p.SourceID, c.PagerDutyFrom = "Q1ABC", ""
	if _, err := c.Send(context.Background(), p, "v"); err == nil || !strings.Contains(err.Error(), "KUBETECTIVE_PAGERDUTY_FROM") {
		t.Errorf("without From: err = %v", err)
	}
	if len(reqs) != 1 {
		t.Errorf("%d requests, want 1", len(reqs))
	}
}

func TestNowhere(t *testing.T) {
	for name, c := range map[string]Config{
		"nothing": {}, "token only": {SlackToken: token}, "channel only": {SlackChannel: "C1"}, "pagerduty for another source": {PagerDutyToken: "x"},
	} {
		if _, err := New(c).Send(context.Background(), payload("X", "y"), "v"); !errors.Is(err, ErrNowhere) {
			t.Errorf("%s: err = %v, want ErrNowhere", name, err)
		}
	}
}

package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
)

const (
	testToken  = "s3cret"
	testSecret = "signing-secret"
)

// testClock is a clock the test moves by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// startAlerts runs an endpoint whose handled payloads arrive on the channel.
func startAlerts(t *testing.T) (*Alerts, chan *alert.Payload, *testClock) {
	t.Helper()
	got := make(chan *alert.Payload, 100)
	clock := &testClock{t: time.Now()}
	a := &Alerts{
		Token: testToken, SlackSigningSecret: testSecret, now: clock.now,
		Handle: func(_ context.Context, p *alert.Payload) error { got <- p; return nil },
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a.Start(ctx)
	return a, got, clock
}

// send posts through the real router, so the provider comes from the path.
func send(a *Alerts, provider, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/alerts/"+provider, strings.NewReader(body))
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	(&REST{Alerts: a}).Handler().ServeHTTP(w, r)
	return w
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

func firing(pod string) string {
	return fmt.Sprintf(`{"version":"4","status":"firing","alerts":[{"status":"firing","labels":{"alertname":"X","namespace":"prod","pod":%q}}]}`, pod)
}

func signed(secret, body string, at time.Time) map[string]string {
	ts := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + ts + ":" + body))
	return map[string]string{
		"Content-Type":              "application/x-www-form-urlencoded",
		"X-Slack-Request-Timestamp": ts,
		"X-Slack-Signature":         "v0=" + hex.EncodeToString(mac.Sum(nil)),
	}
}

func wantHandled(t *testing.T, got chan *alert.Payload) *alert.Payload {
	t.Helper()
	select {
	case p := <-got:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("alert was not handled")
		return nil
	}
}

func wantStatus(t *testing.T, w *httptest.ResponseRecorder, code int, text string) {
	t.Helper()
	if w.Code != code || !strings.Contains(w.Body.String(), text) {
		t.Fatalf("got %d %s, want %d with %q", w.Code, w.Body, code, text)
	}
}

func TestAlertsDisabledWithoutSecrets(t *testing.T) {
	for name, a := range map[string]*Alerts{"nil": nil, "no secrets": {}} {
		if a.Enabled() {
			t.Errorf("%s: enabled", name)
		}
		for _, h := range []map[string]string{nil, bearer(""), bearer("x")} {
			if w := send(a, "alertmanager", firing("a"), h); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s: status = %d, want no such endpoint", name, w.Code)
			}
		}
	}
}

func TestAlertsToken(t *testing.T) {
	a, got, _ := startAlerts(t)
	for name, h := range map[string]map[string]string{
		"missing": nil, "empty": bearer(""), "wrong": bearer("nope"), "prefix": bearer("s3cre"),
		"longer": bearer(testToken + "x"), "basic": {"Authorization": "Basic " + testToken}, "bare": {"Authorization": testToken},
	} {
		w := send(a, "alertmanager", firing("a"), h)
		if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("%s token: status = %d, want 401 with a challenge", name, w.Code)
		}
	}
	wantStatus(t, send(a, "alertmanager", firing("a"), bearer(testToken)), http.StatusAccepted, "pod/prod/a")
	if p := wantHandled(t, got); p.Target != (model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "a"}) {
		t.Errorf("target = %+v", p.Target)
	}
	if len(got) != 0 {
		t.Error("a rejected request was handled")
	}
}

// With only a Slack secret, the other providers must stay closed, also for an
// empty bearer token.
func TestAlertsSlackOnly(t *testing.T) {
	a := &Alerts{SlackSigningSecret: testSecret}
	for _, h := range []map[string]string{nil, bearer(""), {"Authorization": "Bearer"}} {
		wantStatus(t, send(a, "alertmanager", firing("a"), h), http.StatusUnauthorized, "")
	}
}

func TestAlertsSlackSignature(t *testing.T) {
	a, got, clock := startAlerts(t)
	body := url.Values{
		"user_name": {"alice"}, "command": {"/kubetective"}, "text": {"deployment/checkout ns=prod since=2h"},
		"response_url": {"https://hooks.slack.com/commands/T/1/x"},
	}.Encode()
	now := clock.now()

	bad := map[string]map[string]string{
		"unsigned":       {},
		"bearer only":    bearer(testToken),
		"wrong secret":   signed("other", body, now),
		"empty secret":   signed("", body, now),
		"other body":     signed(testSecret, body+"&x=1", now),
		"stale":          signed(testSecret, body, now.Add(-6*time.Minute)),
		"from future":    signed(testSecret, body, now.Add(6*time.Minute)),
		"far timestamp":  {"X-Slack-Request-Timestamp": "9223372036854775807", "X-Slack-Signature": "v0="},
		"text timestamp": {"X-Slack-Request-Timestamp": "now", "X-Slack-Signature": "v0="},
	}
	moved := signed(testSecret, body, now.Add(-6*time.Minute))
	moved["X-Slack-Request-Timestamp"] = strconv.FormatInt(now.Unix(), 10)
	bad["old signature, new timestamp"] = moved
	for name, h := range bad {
		if w := send(a, "slack", body, h); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, w.Code)
		}
	}

	wantStatus(t, send(a, "slack", body, signed(testSecret, body, now)), http.StatusOK, "Investigating deployment/prod/checkout")
	p := wantHandled(t, got)
	if p.Window != 2*time.Hour || p.ResponseURL != "https://hooks.slack.com/commands/T/1/x" {
		t.Errorf("payload = %+v", p)
	}
	// A person who asks twice gets two answers.
	wantStatus(t, send(a, "slack", body, signed(testSecret, body, now)), http.StatusOK, "Investigating")
	wantHandled(t, got)

	// Slack shows the text of a 200 only.
	help := "user_name=alice&text="
	wantStatus(t, send(a, "slack", help, signed(testSecret, help, now)), http.StatusOK, "Name a target")

	// A signature made with the empty key must not open an endpoint that has
	// no signing secret.
	open := &Alerts{Token: testToken}
	for _, h := range []map[string]string{signed("", body, time.Now()), bearer(testToken)} {
		wantStatus(t, send(open, "slack", body, h), http.StatusUnauthorized, "")
	}
}

func TestAlertsAnswersToPayloads(t *testing.T) {
	a, got, _ := startAlerts(t)
	cases := []struct {
		name, provider, body string
		code                 int
		text                 string
	}{
		{"resolved", "alertmanager", `{"alerts":[{"status":"resolved","labels":{"pod":"a"}}]}`, 200, "ignored"},
		{"no target", "alertmanager", `{"alerts":[{"status":"firing","labels":{"alertname":"Watchdog"}}]}`, 200, "ignored"},
		{"annotated", "pagerduty", `{"event":{"event_type":"incident.annotated","data":{"content":"KubeTective: pod/prod/a"}}}`, 200, "ignored"},
		{"not json", "alertmanager", `nope`, 400, "error"},
		{"unknown provider", "email", `{}`, 400, "unknown alert type"},
	}
	for _, c := range cases {
		if w := send(a, c.provider, c.body, bearer(testToken)); w.Code != c.code || !strings.Contains(w.Body.String(), c.text) {
			t.Errorf("%s: got %d %s, want %d with %q", c.name, w.Code, w.Body, c.code, c.text)
		}
	}
	if len(got) != 0 {
		t.Error("something was investigated")
	}
}

func TestAlertsDedup(t *testing.T) {
	a, got, clock := startAlerts(t)
	post := func() *httptest.ResponseRecorder { return send(a, "alertmanager", firing("a"), bearer(testToken)) }

	wantStatus(t, post(), http.StatusAccepted, "accepted")
	wantHandled(t, got)
	clock.add(alertRepeat)
	wantStatus(t, post(), http.StatusOK, "ignored")
	wantStatus(t, send(a, "alertmanager", firing("b"), bearer(testToken)), http.StatusAccepted, "accepted")
	wantHandled(t, got)
	// The ignored repeat must not have extended the wait.
	clock.add(time.Second)
	wantStatus(t, post(), http.StatusAccepted, "accepted")
	wantHandled(t, got)

	clock.add(2 * alertRepeat)
	send(a, "alertmanager", firing("c"), bearer(testToken))
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.seen) != 1 {
		t.Errorf("seen = %v, want expired targets removed", a.seen)
	}
}

// Within the ten minutes, only what was seen already is a repeat.
func TestAlertsDedupLetsNewsThrough(t *testing.T) {
	body := func(name, severity, since string) string {
		return fmt.Sprintf(`{"alerts":[{"status":"firing","startsAt":%q,"labels":{"alertname":%q,"severity":%q,"namespace":"prod","pod":"a"}}]}`, since, name, severity)
	}
	const start, later = "2026-10-01T12:00:00Z", "2026-10-01T12:04:00Z"
	for name, tt := range map[string]struct {
		body string
		want string
	}{
		"the same":             {body("X", "warning", start), "ignored"},
		"without a time":       {body("X", "warning", ""), "ignored"},
		"less severe":          {body("X", "info", start), "ignored"},
		"more severe":          {body("X", "critical", start), "accepted"},
		"resolved in between":  {body("X", "warning", later), "accepted"},
		"another alert":        {body("Y", "warning", start), "accepted"},
		"an unknown severity":  {body("X", "sev-7", start), "accepted"},
		"started before that":  {body("X", "warning", "2026-10-01T11:00:00Z"), "ignored"},
		"a time without sense": {body("X", "warning", "soon"), "ignored"},
	} {
		a, got, _ := startAlerts(t)
		send(a, "alertmanager", body("X", "warning", start), bearer(testToken))
		wantHandled(t, got)
		for i, want := range []string{tt.want, "ignored"} {
			if w := send(a, "alertmanager", tt.body, bearer(testToken)); !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s, %d: got %s, want %s", name, i, w.Body, want)
			}
		}
	}
}

// Alerts with one name and target can be about two disks, two containers or two claims.
func TestAlertsAboutSeveralThingsOfOneTarget(t *testing.T) {
	alertmanager := func(id, labels string) string {
		return `{"groupKey":"g","truncatedAlerts":` + id + `,"alerts":[{"status":"firing","startsAt":"2026-10-01T11:58:00Z","labels":{"alertname":"X","namespace":"prod",` + labels + `}}]}`
	}
	legacy := func(labels string) string {
		return `{"title":"X","ruleName":"X","state":"alerting","evalMatches":[{"tags":{"namespace":"prod",` + labels + `}}]}`
	}
	for name, tt := range map[string]struct {
		provider      string
		first, second string
		want          string
	}{
		"disks":                         {"alertmanager", alertmanager("0", `"node":"node-7","mountpoint":"/"`), alertmanager("0", `"node":"node-7","mountpoint":"/data"`), "accepted"},
		"containers":                    {"alertmanager", alertmanager("0", `"pod":"a","container":"app"`), alertmanager("0", `"pod":"a","container":"proxy"`), "accepted"},
		"Grafana":                       {"grafana", alertmanager("0", `"pod":"a","container":"app"`), alertmanager("0", `"pod":"a","container":"proxy"`), "accepted"},
		"legacy Grafana":                {"grafana", legacy(`"pod":"a","container":"app"`), legacy(`"pod":"a","container":"proxy"`), "accepted"},
		"the same, legacy Grafana":      {"grafana", legacy(`"pod":"a","container":"app"`), legacy(`"container":"app","pod":"a"`), "ignored"},
		"another replica of Prometheus": {"alertmanager", alertmanager("0", `"pod":"a","prometheus_replica":"0"`), alertmanager("0", `"pod":"a","prometheus_replica":"1"`), "ignored"},
		"kube-state-metrics came back":  {"alertmanager", alertmanager("0", `"pod":"a","job":"kube-state-metrics","instance":"10.0.0.1:8080"`), alertmanager("0", `"pod":"a","job":"kube-state-metrics","instance":"10.0.0.2:8080"`), "ignored"},
		"the sender leaves more out":    {"alertmanager", alertmanager("0", `"pod":"a"`), alertmanager("40", `"pod":"a"`), "accepted"},
		"the sender leaves as many out": {"alertmanager", alertmanager("40", `"pod":"a"`), alertmanager("40", `"pod":"a"`), "ignored"},
	} {
		a, got, _ := startAlerts(t)
		wantStatus(t, send(a, tt.provider, tt.first, bearer(testToken)), http.StatusAccepted, "accepted")
		wantHandled(t, got)
		if w := send(a, tt.provider, tt.second, bearer(testToken)); !strings.Contains(w.Body.String(), tt.want) {
			t.Errorf("%s: got %s, want %s", name, w.Body, tt.want)
		}
	}
}

func TestAlertsEveryIncidentIsHandled(t *testing.T) {
	a, got, _ := startAlerts(t)
	body := func(id string) string {
		return fmt.Sprintf(`{"event":{"event_type":"incident.triggered","data":{"id":%q,"title":"pod/prod/a is down"}}}`, id)
	}
	for _, c := range [][2]string{{"P1", "accepted"}, {"P1", "ignored"}, {"P2", "accepted"}} {
		if w := send(a, "pagerduty", body(c[0]), bearer(testToken)); !strings.Contains(w.Body.String(), c[1]) {
			t.Errorf("%s: got %s, want %s", c[0], w.Body, c[1])
		}
	}
	wantHandled(t, got)
	wantHandled(t, got)
}

func TestAlertsQueueFull(t *testing.T) {
	started, release := make(chan struct{}, 100), make(chan struct{})
	a := &Alerts{Token: testToken, SlackSigningSecret: testSecret, Handle: func(context.Context, *alert.Payload) error {
		started <- struct{}{}
		<-release
		return nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Start(ctx)

	post := func(pod string) *httptest.ResponseRecorder {
		return send(a, "alertmanager", firing(pod), bearer(testToken))
	}
	wantStatus(t, post("running"), http.StatusAccepted, "")
	<-started // the worker holds one, the queue is empty
	for i := range alertQueue {
		wantStatus(t, post(fmt.Sprintf("p%d", i)), http.StatusAccepted, "")
	}
	wantStatus(t, post("late"), http.StatusServiceUnavailable, "too many")
	wantStatus(t, post("late"), http.StatusServiceUnavailable, "too many")

	// A command that does not fit must not make the endpoint forget that the
	// same target is already waiting.
	body := "user_name=alice&text=pod/prod/p0"
	wantStatus(t, send(a, "slack", body, signed(testSecret, body, time.Now())), http.StatusServiceUnavailable, "too many")
	wantStatus(t, post("p0"), http.StatusOK, "ignored")

	close(release)
	for range alertQueue {
		<-started
	}
	wantStatus(t, post("late"), http.StatusAccepted, "accepted")
	<-started
}

func TestAlertsOversizedBody(t *testing.T) {
	a, _, _ := startAlerts(t)
	wantStatus(t, send(a, "alertmanager", strings.Repeat("x", 1<<20+1), bearer(testToken)), http.StatusRequestEntityTooLarge, "too large")
}

func TestAlertsWorkerSurvives(t *testing.T) {
	a, got, _ := startAlerts(t)
	a.Handle = func(ctx context.Context, p *alert.Payload) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("investigation has no timeout")
		}
		got <- p
		switch p.Target.Name {
		case "fails":
			return errors.New("no such pod")
		case "panics":
			panic("nil somewhere")
		}
		return nil
	}
	for _, pod := range []string{"fails", "panics", "works"} {
		wantStatus(t, send(a, "alertmanager", firing(pod), bearer(testToken)), http.StatusAccepted, "")
		if p := wantHandled(t, got); p.Target.Name != pod {
			t.Errorf("handled %s, want %s", p.Target.Name, pod)
		}
	}
}

// An alert nobody will investigate must be refused, so the sender retries.
func TestAlertsBeforeStartAndAfterShutdown(t *testing.T) {
	started, done := make(chan struct{}), make(chan struct{})
	a := &Alerts{Token: testToken, SlackSigningSecret: testSecret, Handle: func(ctx context.Context, _ *alert.Payload) error {
		close(started)
		<-ctx.Done()
		close(done)
		return ctx.Err()
	}}
	post := func() *httptest.ResponseRecorder {
		return send(a, "alertmanager", firing("a"), bearer(testToken))
	}
	body := "user_name=alice&text=pod/prod/a"
	wantStatus(t, post(), http.StatusServiceUnavailable, "")
	wantStatus(t, send(a, "slack", body, signed(testSecret, body, time.Now())), http.StatusServiceUnavailable, "")

	ctx, cancel := context.WithCancel(context.Background())
	a.Start(ctx)
	wantStatus(t, post(), http.StatusAccepted, "") // not a repeat of the refused one
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not stop the investigation")
	}
	wantStatus(t, send(a, "alertmanager", firing("b"), bearer(testToken)), http.StatusServiceUnavailable, "")
}

// The sender of a waiting alert got a 202, so it will not send it again soon.
func TestDrain(t *testing.T) {
	logged := func(t *testing.T) *lockedBuffer {
		var b lockedBuffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&b, nil)))
		t.Cleanup(func() { slog.SetDefault(old) })
		return &b
	}
	start := func(t *testing.T, handle func(context.Context, *alert.Payload) error) *Alerts {
		a := &Alerts{Token: testToken, Handle: handle}
		a.Start(context.Background())
		for _, pod := range []string{"a", "b", "c"} {
			wantStatus(t, send(a, "alertmanager", firing(pod), bearer(testToken)), http.StatusAccepted, "")
		}
		return a
	}
	t.Run("in time", func(t *testing.T) {
		b := logged(t)
		var done []string
		a := start(t, func(_ context.Context, p *alert.Payload) error {
			time.Sleep(10 * time.Millisecond)
			done = append(done, p.Target.Name)
			return nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		a.Drain(ctx)
		if got := strings.Join(done, " "); got != "a b c" || strings.Contains(b.String(), "not answered") {
			t.Errorf("answered %q, log:\n%s", got, b)
		}
		wantStatus(t, send(a, "alertmanager", firing("d"), bearer(testToken)), http.StatusServiceUnavailable, "not accepting")
		a.Drain(ctx) // twice does no harm
	})
	for name, stuck := range map[string]bool{"too late": false, "too late, and stuck": true} {
		t.Run(name, func(t *testing.T) {
			b := logged(t)
			end := make(chan struct{})
			a := start(t, func(ctx context.Context, _ *alert.Payload) error {
				if stuck {
					<-end
				}
				<-ctx.Done()
				return ctx.Err()
			})
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			a.Drain(ctx)
			defer func() { close(end); <-a.done }() // its log must not reach the next test
			for _, pod := range []string{"a", "b", "c"} {
				if got := strings.Count(b.String(), "alerts=X targets=pod/prod/"+pod+" "); got != 1 {
					t.Errorf("%s is in the log %d times:\n%s", pod, got, b)
				}
			}
		})
	}
	t.Run("the reply of Slack is cut off", func(t *testing.T) {
		b := logged(t)
		a := start(t, func(ctx context.Context, p *alert.Payload) error {
			<-ctx.Done()
			if p.Target.Name == "a" {
				return fmt.Errorf("answer: %w", alert.Unsure{Err: ctx.Err()})
			}
			return ctx.Err()
		})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		a.Drain(ctx)
		if s := b.String(); strings.Count(s, "not sure if the answer to this alert was posted") != 1 || strings.Count(s, "alert not answered") != 2 || !strings.Contains(s, `was posted" provider=alertmanager alerts=X targets=pod/prod/a `) {
			t.Errorf("log:\n%s", s)
		}
	})
	(*Alerts)(nil).Drain(context.Background())
	(&Alerts{}).Drain(context.Background())
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestAlertsConcurrentRepeats(t *testing.T) {
	a, got, _ := startAlerts(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { send(a, "alertmanager", firing("same"), bearer(testToken)) })
	}
	wg.Wait()
	wantHandled(t, got)
	send(a, "alertmanager", firing("last"), bearer(testToken))
	if p := wantHandled(t, got); p.Target.Name != "last" {
		t.Errorf("%s was investigated twice", p.Target)
	}
}

func TestRepeatKeyKeepsProvidersApart(t *testing.T) {
	ref := model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "web"}
	one := alert.Single{Name: "X", Target: ref}
	if keyOf(&alert.Payload{Kind: alert.PagerDuty}, one, alert.Series{}) == keyOf(&alert.Payload{Kind: alert.Alertmanager}, one, alert.Series{}) {
		t.Error("a PagerDuty incident would get no note after an Alertmanager alert")
	}
}

func firingGroup(pods ...string) string {
	var alerts []string
	for _, p := range pods {
		alerts = append(alerts, fmt.Sprintf(`{"status":"firing","labels":{"alertname":"X","namespace":"prod","pod":%q}}`, p))
	}
	return `{"version":"4","status":"firing","alerts":[` + strings.Join(alerts, ",") + `]}`
}

// A group is sent again when an alert joins it. Only the new target is looked at.
func TestAlertsGroupThatGrows(t *testing.T) {
	a, got, clock := startAlerts(t)
	asks := func(pods ...string) string {
		t.Helper()
		w := send(a, "alertmanager", firingGroup(pods...), bearer(testToken))
		if w.Code != http.StatusAccepted {
			return "ignored"
		}
		p := <-got
		var out []string
		for _, r := range p.Targets() {
			out = append(out, r.Name)
		}
		return fmt.Sprintf("%s, before %d", strings.Join(out, " "), p.Before)
	}
	for _, c := range [][2]string{{"a-1 b-1", "a-1 b-1, before 0"}, {"b-1 a-1", "ignored"}, {"a-1 b-1 c-1", "c-1, before 2"}, {"c-1", "ignored"}} {
		if s := asks(strings.Fields(c[0])...); s != c[1] {
			t.Errorf("%s: got %q, want %q", c[0], s, c[1])
		}
	}
	clock.add(alertRepeat + time.Second)
	if s := asks("a-1", "b-1", "c-1"); s != "a-1 b-1 c-1, before 0" {
		t.Errorf("later: %q", s)
	}
}

// What one answer did not get to has another chance when the group repeats.
func TestAlertsLeftTargets(t *testing.T) {
	got := make(chan string, 10)
	a := &Alerts{Token: testToken, Handle: func(_ context.Context, p *alert.Payload) error {
		var names []string
		for _, r := range p.Targets() {
			names = append(names, r.Name)
		}
		got <- strings.Join(names, " ")
		if len(names) > 2 {
			return alert.Left(p.Targets()[2:])
		}
		return nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Start(ctx)
	send(a, "alertmanager", firingGroup("a-1", "b-1", "c-1", "d-1"), bearer(testToken))
	if s := <-got; s != "a-1 b-1 c-1 d-1" {
		t.Fatal(s)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if send(a, "alertmanager", firingGroup("a-1", "b-1", "c-1", "d-1"), bearer(testToken)).Code == http.StatusAccepted {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if s := <-got; !strings.HasSuffix(s, "d-1") || strings.Contains(s, "a-1") {
		t.Errorf("the second time: %s", s)
	}
}

package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/model"
)

const (
	alertQueue   = 32
	alertTimeout = 3 * time.Minute
	// alertRepeat is how long the same target is not investigated again.
	// Alertmanager repeats a firing alert, and one broken workload usually
	// raises several.
	alertRepeat = 10 * time.Minute
	slackMaxAge = 5 * time.Minute
	// drainGrace is for an investigation to end after it was told to.
	drainGrace   = 2 * time.Second
	notAccepting = "not accepting alerts right now"
)

// Alerts receives alert webhooks, investigates in the background and answers
// where the alert came from. Webhook senders wait only a few seconds, so the
// request returns before the investigation starts.
type Alerts struct {
	// Token is the bearer token senders must present.
	Token string
	// SlackSigningSecret verifies slash commands. Slack signs its requests and
	// cannot send a bearer token.
	SlackSigningSecret string
	// Handle investigates the targets of one notification and replies. A
	// alert.Left says that it answered, and which targets it did not get to.
	Handle func(ctx context.Context, p *alert.Payload) error

	queue chan *alert.Payload

	ctx  context.Context // of the worker
	stop context.CancelFunc
	done chan struct{} // closed when the worker has ended
	// stopping is closed when no more alerts are taken.
	stopping chan struct{}

	mu   sync.Mutex
	open bool             // whether the queue takes alerts
	busy *alert.Payload   // what the worker looks at
	now  func() time.Time // nil means time.Now
	seen map[seenKey]seenAlert
}

// seenKey is an alert on a target. The senders are apart: an incident in PagerDuty
// needs its own note even when Alertmanager already sent the same target.
type seenKey struct {
	kind   alert.Kind
	target model.ResourceRef
	name   string
	series string
}

type seenAlert struct {
	at, since time.Time
	severity  string
	truncated int
}

// Enabled reports whether any sender can be authenticated.
func (a *Alerts) Enabled() bool { return a != nil && (a.Token != "" || a.SlackSigningSecret != "") }

// Start runs the worker until ctx ends or Drain is called. Investigations run one at
// a time, so a storm of alerts does not become a storm of API requests.
func (a *Alerts) Start(ctx context.Context) {
	stopping := make(chan struct{})
	ctx, stop := context.WithCancel(alert.WithStopping(ctx, stopping))
	queue, done := make(chan *alert.Payload, alertQueue), make(chan struct{})
	a.mu.Lock()
	a.queue, a.seen, a.open = queue, map[seenKey]seenAlert{}, true
	a.ctx, a.stop, a.done, a.stopping = ctx, stop, done, stopping
	a.mu.Unlock()
	context.AfterFunc(ctx, a.close)
	go func() {
		defer close(done)
		defer stop()
		for p := range queue {
			if ctx.Err() != nil {
				unanswered(p, p.Targets(), context.Cause(ctx))
				continue
			}
			a.work(ctx, p)
		}
	}()
}

// close ends the queue. The worker still gets what is in it.
func (a *Alerts) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.open {
		a.open = false
		close(a.queue)
		close(a.stopping)
	}
}

// Drain takes no more alerts and answers the ones that wait. Their senders got a 202,
// so they do not send them again soon. What is not answered when ctx ends is in the
// log by name.
func (a *Alerts) Drain(ctx context.Context) {
	if a == nil || a.done == nil {
		return
	}
	a.close()
	select {
	case <-a.done:
		return
	case <-ctx.Done():
	}
	a.stop()
	select {
	case <-a.done:
	case <-time.After(drainGrace):
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.busy != nil {
			unanswered(a.busy, a.busy.Targets(), ctx.Err())
		}
		for p := range a.queue {
			unanswered(p, p.Targets(), ctx.Err())
		}
	}
}

func (a *Alerts) work(ctx context.Context, p *alert.Payload) {
	a.setBusy(p)
	defer a.setBusy(nil)
	var left alert.Left
	err := a.handle(ctx, p)
	if errors.As(err, &left) {
		a.forget(p, left)
		slog.Info("alert answered in part", "provider", string(p.Kind), "targets_left", len(left), "targets", names(left))
	} else if err != nil {
		// The next repeat of the alert is another chance.
		a.forget(p, p.Targets())
		unanswered(p, p.Targets(), err)
	}
}

func (a *Alerts) setBusy(p *alert.Payload) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.busy = p
}

// unanswered puts an alert into the log by name, so that somebody can look at it.
func unanswered(p *alert.Payload, targets []model.ResourceRef, err error) {
	alerts := []string{}
	for _, one := range p.Alerts {
		if n := one.Display(); n != "" && !slices.Contains(alerts, n) {
			alerts = append(alerts, n)
		}
	}
	if one := (alert.Single{Name: p.AlertName}); len(alerts) == 0 && p.AlertName != "" {
		alerts = append(alerts, one.Display())
	}
	msg := "alert not answered"
	if u := (alert.Unsure{}); errors.As(err, &u) {
		msg = "not sure if the answer to this alert was posted"
	}
	slog.Warn(msg, "provider", string(p.Kind), "alerts", strings.Join(alerts, ", "), "targets", names(targets), "error", err)
}

func names(targets []model.ResourceRef) string {
	var out []string
	for _, t := range targets {
		out = append(out, t.String())
	}
	return strings.Join(out, ", ")
}

// handle runs one investigation. Unlike a request handler, the worker has no
// net/http above it that keeps a panic from ending the server.
func (a *Alerts) handle(ctx context.Context, p *alert.Payload) (err error) {
	ctx, cancel := context.WithTimeout(ctx, alertTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v\n%s", r, debug.Stack())
		}
	}()
	return a.Handle(ctx, p)
}

// takes reports whether the worker still answers. The end of its context closes the
// queue a moment later. The caller holds a.mu.
func (a *Alerts) takes() bool { return a.open && a.ctx.Err() == nil }

func (a *Alerts) running() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.takes()
}

// enqueue gives an alert to the worker. If that is not possible, it says why.
func (a *Alerts) enqueue(p *alert.Payload) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.takes() {
		return notAccepting
	}
	select {
	case a.queue <- p:
		return ""
	default:
		return "too many alerts waiting"
	}
}

// clock returns the current time. The caller must not hold a.mu.
func (a *Alerts) clock() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.now == nil {
		return time.Now()
	}
	return a.now()
}

func (a *Alerts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	kind := alert.Kind(r.PathValue("provider"))
	if kind == alert.Slack {
		if !a.slackSigned(r, body) {
			writeErr(w, http.StatusUnauthorized, "invalid Slack signature")
			return
		}
		body = slackForm(body)
	} else if !a.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErr(w, http.StatusUnauthorized, "missing or wrong bearer token")
		return
	}

	p, err := alert.Parse(kind, body)
	switch {
	case errors.Is(err, alert.ErrNotFiring):
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": err.Error()})
		return
	case kind == alert.Slack && err != nil:
		// Slack shows this text to the person who typed the command.
		writeJSON(w, http.StatusOK, map[string]string{"text": "Name a target, for example: deployment/checkout ns=prod since=2h"})
		return
	case errors.Is(err, alert.ErrNoTarget):
		// The sender cannot fix this by retrying.
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": err.Error()})
		return
	case err != nil:
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	if !a.running() {
		writeErr(w, http.StatusServiceUnavailable, notAccepting)
		return
	}
	// A person who asks again wants a new answer.
	if kind != alert.Slack && !a.first(p) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "this target was investigated a moment ago"})
		return
	}
	if why := a.enqueue(p); why != "" {
		if kind != alert.Slack { // a command did not register its target
			a.forget(p, p.Targets())
		}
		writeErr(w, http.StatusServiceUnavailable, why)
		return
	}
	if kind == alert.Slack {
		writeJSON(w, http.StatusOK, map[string]string{"text": "Investigating " + p.Target.String()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "accepted", "target": p.Target.String(), "targets": len(p.Targets())})
}

func (a *Alerts) authorized(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && a.Token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(a.Token)) == 1
}

// slackSigned checks Slack's v0 request signature. The timestamp is part of
// it, so an old request cannot be sent again.
func (a *Alerts) slackSigned(r *http.Request, body []byte) bool {
	if a.SlackSigningSecret == "" {
		return false
	}
	ts := r.Header.Get("X-Slack-Request-Timestamp")
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || a.clock().Sub(time.Unix(sec, 0)).Abs() > slackMaxAge {
		return false
	}
	mac := hmac.New(sha256.New, []byte(a.SlackSigningSecret))
	mac.Write([]byte("v0:" + ts + ":"))
	mac.Write(body)
	want := "v0=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(r.Header.Get("X-Slack-Signature")))
}

// slackForm turns the form Slack posts into the JSON shape the parser reads.
func slackForm(body []byte) []byte {
	v, err := url.ParseQuery(string(body))
	if err != nil {
		return nil
	}
	m := map[string]string{}
	for k := range v {
		m[k] = v.Get(k)
	}
	out, _ := json.Marshal(m)
	return out
}

// first registers the alerts of a payload and takes out the ones that were
// investigated a moment ago. It reports whether one is left. Another alert on the
// same target can have another cause, so it is looked at. So is an alert that got
// more severe, or that was resolved in between.
func (a *Alerts) first(p *alert.Payload) bool {
	now := a.clock()
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, s := range a.seen {
		if now.Sub(s.at) > alertRepeat {
			delete(a.seen, k)
		}
	}
	repeat := func(one alert.Single) bool {
		return !slices.ContainsFunc(one.All(), func(x alert.Series) bool {
			s, ok := a.seen[keyOf(p, one, x)]
			return !ok || alert.Higher(one.Severity, s.severity) || !s.since.IsZero() && x.Since.After(s.since)
		})
	}
	note := func(one alert.Single) {
		for _, x := range one.All() {
			a.seen[keyOf(p, one, x)] = seenAlert{at: now, since: x.Since, severity: one.Severity}
		}
	}
	if len(p.Alerts) == 0 {
		one := alert.Single{Name: p.AlertName, Target: p.Target, Series: []alert.Series{{ID: p.Print}}}
		if repeat(one) {
			return false
		}
		note(one)
		return true
	}
	// Nobody knows what the sender left out, so more of it is news.
	more := p.Truncated > a.seen[leftOut(p)].truncated
	if !p.Without(repeat) && !more {
		return false
	}
	if more {
		a.seen[leftOut(p)] = seenAlert{at: now, truncated: p.Truncated}
	}
	for _, one := range p.Alerts {
		note(one)
	}
	return true
}

// leftOut is the key for the number of alerts that the sender cut off.
func leftOut(p *alert.Payload) seenKey {
	return seenKey{kind: p.Kind, name: p.SourceID, series: "left out"}
}

func keyOf(p *alert.Payload, one alert.Single, x alert.Series) seenKey {
	k := seenKey{kind: p.Kind, target: one.Target, name: one.Name, series: x.ID}
	if p.Kind == alert.PagerDuty && p.SourceID != "" {
		k.name = p.SourceID
	}
	return k
}

func (a *Alerts) forget(p *alert.Payload, targets []model.ResourceRef) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.seen, leftOut(p))
	for k := range a.seen {
		if k.kind == p.Kind && slices.Contains(targets, k.target) {
			delete(a.seen, k)
		}
	}
}

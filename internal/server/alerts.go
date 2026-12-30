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

	mu   sync.Mutex
	ctx  context.Context  // of the worker, nil before Start
	now  func() time.Time // nil means time.Now
	seen map[seenKey]seenAlert
}

// seenKey is an alert on a target. The senders are apart: an incident in PagerDuty
// needs its own note even when Alertmanager already sent the same target.
type seenKey struct {
	kind   alert.Kind
	target model.ResourceRef
	name   string
}

type seenAlert struct {
	at, since time.Time
	severity  string
}

// Enabled reports whether any sender can be authenticated.
func (a *Alerts) Enabled() bool { return a != nil && (a.Token != "" || a.SlackSigningSecret != "") }

// Start runs the worker until ctx ends. Investigations run one at a time, so a
// storm of alerts does not become a storm of API requests.
func (a *Alerts) Start(ctx context.Context) {
	queue := make(chan *alert.Payload, alertQueue)
	a.mu.Lock()
	a.ctx, a.queue, a.seen = ctx, queue, map[seenKey]seenAlert{}
	a.mu.Unlock()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case p := <-queue:
				if ctx.Err() != nil {
					return
				}
				var left alert.Left
				err := a.handle(ctx, p)
				if errors.As(err, &left) {
					a.forget(p.Kind, left)
					slog.Info("alert answered in part", "provider", string(p.Kind), "targets_left", len(left))
				} else if err != nil {
					// The next repeat of the alert is another chance.
					a.forget(p.Kind, p.Targets())
					slog.Warn("alert not answered", "provider", string(p.Kind), "target", p.Target.String(), "error", err)
				}
			}
		}
	}()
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

// running returns the queue of the worker, or nil when nobody reads it: before
// Start and after shutdown.
func (a *Alerts) running() chan *alert.Payload {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx == nil || a.ctx.Err() != nil {
		return nil
	}
	return a.queue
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

	queue := a.running()
	if queue == nil {
		writeErr(w, http.StatusServiceUnavailable, "not accepting alerts right now")
		return
	}
	// A person who asks again wants a new answer.
	if kind != alert.Slack && !a.first(p) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "this target was investigated a moment ago"})
		return
	}
	select {
	case queue <- p:
	default:
		if kind != alert.Slack { // a command did not register its target
			a.forget(p.Kind, p.Targets())
		}
		writeErr(w, http.StatusServiceUnavailable, "too many alerts waiting")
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
		s, ok := a.seen[keyOf(p, one)]
		return ok && !alert.Higher(one.Severity, s.severity) && (s.since.IsZero() || !one.Since.After(s.since))
	}
	if len(p.Alerts) == 0 {
		one := alert.Single{Name: p.AlertName, Target: p.Target}
		if repeat(one) {
			return false
		}
		a.seen[keyOf(p, one)] = seenAlert{at: now}
		return true
	}
	if !p.Without(repeat) {
		return false
	}
	for _, one := range p.Alerts {
		a.seen[keyOf(p, one)] = seenAlert{at: now, since: one.Since, severity: one.Severity}
	}
	return true
}

func keyOf(p *alert.Payload, one alert.Single) seenKey {
	k := seenKey{kind: p.Kind, target: one.Target, name: one.Name}
	if p.Kind == alert.PagerDuty && p.SourceID != "" {
		k.name = p.SourceID
	}
	return k
}

func (a *Alerts) forget(kind alert.Kind, targets []model.ResourceRef) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k := range a.seen {
		if k.kind == kind && slices.Contains(targets, k.target) {
			delete(a.seen, k)
		}
	}
}

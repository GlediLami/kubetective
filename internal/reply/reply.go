// Package reply posts a verdict back to where an alert came from: the Slack
// thread of the alert, or the notes of the PagerDuty incident.
package reply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/GlediLami/kubetective/internal/alert"
)

// Config holds the credentials for replies. Empty fields turn a channel off.
type Config struct {
	SlackToken     string // bot token with chat:write and channels:history
	SlackChannel   string // channel id where alerts are posted
	PagerDutyToken string // REST API key
	PagerDutyFrom  string // email of a PagerDuty user, required by the notes API
}

// ErrNowhere means no reply channel is configured for the alert.
var ErrNowhere = errors.New("no reply channel configured for this alert")

// Client posts replies. The zero value of the unexported fields is production.
type Client struct {
	Config
	HTTP *http.Client

	slackAPI, pagerDutyAPI string
	retryWait              time.Duration
}

// New returns a client for the public Slack and PagerDuty APIs.
func New(c Config) *Client {
	return &Client{
		Config:       c,
		slackAPI:     "https://slack.com/api",
		pagerDutyAPI: "https://api.pagerduty.com",
		retryWait:    5 * time.Second,
		HTTP: &http.Client{
			Timeout: 10 * time.Second,
			// The verdict and the token go to the host that was asked, and
			// nowhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Send answers an alert with text and says where the answer went.
func (c *Client) Send(ctx context.Context, p *alert.Payload, text string) (string, error) {
	return c.SendWithLink(ctx, p, text, "")
}

// SendWithLink is Send with a link below the text. The link must come from the
// configuration: it is the one part that a channel may render as a link.
func (c *Client) SendWithLink(ctx context.Context, p *alert.Payload, text, link string) (string, error) {
	switch {
	case p.ResponseURL != "":
		return "slack", c.respond(ctx, p.ResponseURL, slackMessage(text, link))
	case p.Kind == alert.PagerDuty && c.PagerDutyToken != "" && p.SourceID != "":
		if link != "" {
			text += "\nReport: " + link
		}
		return "pagerduty incident " + p.SourceID, c.note(ctx, p.SourceID, text)
	case c.SlackToken != "" && c.SlackChannel != "":
		return c.thread(ctx, p, slackMessage(text, link))
	}
	return "", ErrNowhere
}

// Post sends text to the Slack channel, outside any thread.
func (c *Client) Post(ctx context.Context, text string) error {
	if c.SlackToken == "" || c.SlackChannel == "" {
		return errors.New("posting to Slack needs KUBETECTIVE_SLACK_TOKEN and KUBETECTIVE_SLACK_CHANNEL")
	}
	return c.slack(ctx, http.MethodPost, "chat.postMessage", nil,
		map[string]any{"channel": c.SlackChannel, "text": slackText(text), "unfurl_links": false}, nil)
}

// respond answers a slash command. The URL comes from the request, so only
// Slack's own host is accepted. The message is already escaped.
func (c *Client) respond(ctx context.Context, raw, message string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "hooks.slack.com" || u.User != nil {
		return errors.New("slack response_url does not point to hooks.slack.com")
	}
	_, err = c.do(ctx, http.MethodPost, raw, nil, map[string]any{"response_type": "in_channel", "text": message})
	return err
}

// thread finds the message the alerting system posted and answers below it.
// The alerting system posts to Slack at about the same time as it calls us, so
// the message may not be there yet. The answer is already escaped.
//
// A server that stops has other alerts to answer. Then the answer goes to the channel
// at once.
func (c *Client) thread(ctx context.Context, p *alert.Payload, message string) (string, error) {
	ts, err := c.lookUp(ctx, p)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	msg := map[string]any{"channel": c.SlackChannel, "text": message, "unfurl_links": false}
	where := "slack channel (the alert message was not found)"
	if ts != "" {
		msg["thread_ts"] = ts
		where = "slack thread"
	} else if errors.Is(err, errStopping) {
		where = "slack channel (the server stops, so nothing waited for the alert message)"
	} else if err != nil {
		where = fmt.Sprintf("slack channel (the thread could not be looked up: %v)", err)
	}
	return where, c.slack(ctx, http.MethodPost, "chat.postMessage", nil, msg, nil)
}

var errStopping = errors.New("the server stops")

// lookUp looks for the message of the alert up to three times.
func (c *Client) lookUp(ctx context.Context, p *alert.Payload) (ts string, err error) {
	stopping := alert.Stopping(ctx)
	look, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := make(chan struct{})
	defer close(stop)
	go func() { // a request that hangs must not hold up the others
		select {
		case <-stopping:
			cancel()
		case <-stop:
		}
	}()
	for try := 0; try < 3 && ts == ""; try++ {
		if try > 0 {
			select {
			case <-look.Done():
			case <-time.After(c.retryWait):
			}
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		select {
		case <-stopping:
			return "", errStopping
		default:
		}
		if ts, err = c.findAlert(look, p); err != nil {
			select {
			case <-stopping:
				return "", errStopping
			default:
				return "", err // a verdict outside the thread beats no verdict
			}
		}
	}
	return ts, nil
}

// findAlert returns the timestamp of the newest recent message that names the
// alert. If several do, one that names exactly the target wins, then one that
// contains its name: an alert for "api" must not be answered below the one for
// "api-gateway", but a pod name does name its deployment.
func (c *Client) findAlert(ctx context.Context, p *alert.Payload) (string, error) {
	if p.AlertName == "" {
		return "", nil
	}
	var out struct {
		Messages []map[string]any `json:"messages"`
	}
	q := url.Values{
		"channel": {c.SlackChannel}, "limit": {"50"},
		"oldest": {strconv.FormatInt(time.Now().Add(-15*time.Minute).Unix(), 10)},
	}
	if err := c.slack(ctx, http.MethodGet, "conversations.history", q, nil, &out); err != nil {
		return "", err
	}
	best, ts := 0, ""
	for _, m := range out.Messages { // newest first
		text := messageText(m)
		if !named(text, p.AlertName, "") {
			continue
		}
		match := 1
		if named(text, p.Target.Name, "-") {
			match = 3
		} else if strings.Contains(text, p.Target.Name) {
			match = 2
		}
		if t, _ := m["ts"].(string); match > best && t != "" {
			best, ts = match, t
		}
	}
	return ts, nil
}

// messageText joins every string of a message. Alerts carry their text in
// attachments or blocks, depending on the sender. The values are decoded
// first: Slack sends "CPU > 90%" as "CPU &gt; 90%", and JSON escapes on top.
func messageText(v any) string {
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			b.WriteString(html.UnescapeString(v) + "\n")
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(v)
	return b.String()
}

// named reports whether text contains name as a whole word. Letters, digits
// and the characters in extra continue a word.
func named(text, name, extra string) bool {
	if name == "" {
		return false
	}
	inWord := func(r rune) bool {
		return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(extra, r))
	}
	for from := 0; ; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(name)
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if !inWord(before) && !inWord(after) {
			return true
		}
		_, size := utf8.DecodeRuneInString(name)
		from = start + size
	}
}

func (c *Client) slack(ctx context.Context, method, call string, q url.Values, body, out any) error {
	u := c.slackAPI + "/" + call
	if q != nil {
		u += "?" + q.Encode()
	}
	raw, err := c.do(ctx, method, u, map[string]string{"Authorization": "Bearer " + c.SlackToken}, body)
	if err != nil {
		return err
	}
	// Slack reports errors with status 200.
	var st struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("slack %s: %w", call, err)
	}
	if !st.OK {
		return fmt.Errorf("slack %s: %s", call, st.Error)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

var pdIDRE = regexp.MustCompile(`^[A-Za-z0-9]{1,32}$`)

func (c *Client) note(ctx context.Context, id, text string) error {
	if !pdIDRE.MatchString(id) {
		return fmt.Errorf("invalid PagerDuty incident id %q", id)
	}
	if c.PagerDutyFrom == "" {
		return errors.New("PagerDuty notes need the email of a PagerDuty user (KUBETECTIVE_PAGERDUTY_FROM)")
	}
	_, err := c.do(ctx, http.MethodPost, c.pagerDutyAPI+"/incidents/"+id+"/notes",
		map[string]string{"Authorization": "Token token=" + c.PagerDutyToken, "From": c.PagerDutyFrom},
		map[string]any{"note": map[string]string{"content": "KubeTective: " + text}})
	return err
}

func (c *Client) do(ctx context.Context, method, u string, header map[string]string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, errors.New("invalid reply request")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	var sent atomic.Bool
	if method == http.MethodPost {
		req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			WroteRequest: func(i httptrace.WroteRequestInfo) { sent.Store(i.Err == nil) },
		}))
	}
	// What was sent and got no reply can be posted all the same.
	unsure := func(err error) error {
		if sent.Load() {
			return alert.Unsure{Err: err}
		}
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// A url.Error prints the URL, and a response_url is a credential.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, unsure(fmt.Errorf("reply to %s: %w", req.URL.Host, err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, unsure(fmt.Errorf("reply to %s: %w", req.URL.Host, err))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("reply to %s: status %s", req.URL.Host, resp.Status)
	}
	return raw, nil
}

// slackMessage puts the link below the block, because Slack does not make links
// inside of one.
func slackMessage(text, link string) string {
	msg := slackText(text)
	if link != "" {
		msg += "\n<" + strings.NewReplacer("&", "&amp;", "<", "%3C", ">", "%3E", "|", "%7C").Replace(link) + ">"
	}
	return msg
}

// slackText escapes the three characters Slack gives a meaning, which also
// disables <!channel> and <@user>, and sets the text in a block so its layout
// survives.
func slackText(s string) string {
	s = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "```", "'''").Replace(s)
	return "```\n" + s + "\n```"
}

package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/alertgroup"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/reply"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/together"
	"github.com/GlediLami/kubetective/pkg/api"
)

const (
	// sameCause is how long a cause that was explained is only pointed to.
	sameCause = 15 * time.Minute
	// maxPointers is how many of these answers a cause gets in one Slack channel.
	// After that, only what the channel does not know yet is posted.
	maxPointers = 5
)

// explained is a full answer that later alerts can point to.
type explained struct {
	report.Answered
	pointers int
	heard    map[string]*heard // by workload
	behind   root
}

// topic is a cause that was explained, and what a notification says about it.
type topic struct {
	*explained
	text      string
	facts     []affected
	behind    root
	unnamed   []model.GroupedAlert
	changed   []string
	unrelated bool // an alert is known to be about something else
}

func newTopic(e *explained, text string, behind root, facts []affected) topic {
	t := topic{explained: e, text: text, behind: behind, facts: facts}
	t.unnamed, t.changed = e.news(facts)
	if behind.text != "" && !behind.cause.same(e.behind.cause) {
		t.changed = append(t.changed, report.Line(behind.text))
	}
	t.unrelated = slices.ContainsFunc(facts, func(f affected) bool { return f.why == report.OtherMatter })
	return t
}

func (t topic) new() bool { return len(t.unnamed)+len(t.changed) > 0 }

// answerer investigates the alerts that serve receives, and replies. The worker
// of server.Alerts calls it one at a time, so it has no lock. What it remembers is
// gone after a restart. Then the full answer comes once more.
type answerer struct {
	investigate func(ctx context.Context, target model.ResourceRef, window time.Duration, a *model.FiringAlert) (*api.InvestigationResult, error)
	cluster     alertgroup.Cluster
	send        func(ctx context.Context, p *alert.Payload, text, link string) (string, error)
	window      time.Duration
	baseURL     string
	now         func() time.Time

	said map[string]*explained // by channel and cause
}

func newAnswerer(answers *reply.Client, st config.Settings, baseURL, kubeconfig, kubeCtx string) *answerer {
	a := &answerer{send: answers.SendWithLink, window: 30 * time.Minute, baseURL: baseURL, now: time.Now, said: map[string]*explained{}, cluster: clusterReader(kubeconfig, kubeCtx)}
	if d, err := time.ParseDuration(st.Since); err == nil && d > 0 {
		a.window = d
	}
	a.investigate = func(ctx context.Context, target model.ResourceRef, window time.Duration, f *model.FiringAlert) (*api.InvestigationResult, error) {
		return runInvestigationPipeline(ctx, target, window, investigateOptions{kubeconfig: kubeconfig, context: kubeCtx, alert: f})
	}
	return a
}

// clusterReader reads single pods, to find the ones of one workload, and the nodes, to
// find the one that an alert is about.
func clusterReader(kubeconfig, kubeCtx string) alertgroup.Cluster {
	connect := func() (kubernetes.Interface, error) {
		choice, err := chooseCluster(kubeconfig, kubeCtx)
		if err != nil {
			return nil, err
		}
		client, _, err := k8scollect.Client(choice.kubeconfig, choice.context)
		return client, err
	}
	return alertgroup.Cluster{
		Nodes: func(ctx context.Context) ([]corev1.Node, bool) {
			client, err := connect()
			if err != nil {
				return nil, false
			}
			return k8scollect.AllNodes(ctx, client)
		},
		Pod: func(ctx context.Context, ns, name string) (*corev1.Pod, error) {
			client, err := connect()
			if err != nil {
				return nil, err
			}
			return client.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
		},
	}
}

func (a *answerer) handle(ctx context.Context, asked *alert.Payload) error {
	p := alertgroup.FindNodes(ctx, asked, a.cluster)
	if p.Target.Name == "" {
		return a.reply(ctx, p, report.Unplaced(p.Unplaced()), "")
	}
	err := a.answer(ctx, p)
	var left alert.Left
	if errors.As(err, &left) {
		return leftOf(asked, p, left)
	}
	return err
}

// leftOf names what was left out the way the notification did, because its sender
// repeats it like that.
func leftOf(asked, found *alert.Payload, left alert.Left) alert.Left {
	var out alert.Left
	for i, a := range found.Alerts {
		if t := asked.Alerts[i].Target; slices.Contains(left, a.Target) && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

func (a *answerer) answer(ctx context.Context, p *alert.Payload) error {
	window := p.Window
	if window == 0 {
		window = a.window
	}
	// A person who asks wants the whole answer.
	asked := p.Kind == alert.Slack
	if len(p.Targets()) > 1 {
		return a.many(ctx, p, window)
	}
	res, err := a.investigate(ctx, p.Target, window, p.Firing())
	if err != nil {
		a.failed(ctx, p)
		return err
	}
	cause := together.Of(res)
	if asked || cause == nil {
		return a.reply(ctx, p, plainAnswer(p, res), report.Link(a.baseURL, res))
	}
	key, facts := causeKey(p, cause.Key(), cause.Text), factsOf(p, res)
	if old := a.earlier(key); old != nil {
		t := newTopic(old, cause.Text, root{}, facts)
		return a.point(ctx, p, []topic{t}, func(known []report.Answered) string {
			said := func(f affected) bool { return slices.Contains(known[0].News, report.AlertLine(f.line())) }
			return complete(p, slices.DeleteFunc(slices.Clone(facts), said), report.Pointer(res, known[0]))
		})
	}
	if err := a.reply(ctx, p, plainAnswer(p, res), report.Link(a.baseURL, res)); err != nil {
		return err
	}
	a.remember(key, report.RecordName(res), report.Link(a.baseURL, res)).hear(a.now(), facts)
	return nil
}

// plainAnswer is the answer about one target.
func plainAnswer(p *alert.Payload, res *api.InvestigationResult) string {
	return complete(p, factsOf(p, res), report.Plain(res))
}

// complete adds what the text about one target does not say: its other alerts, the
// ones without a target, and the ones that nobody looked at.
func complete(p *alert.Payload, facts []affected, text string) string {
	if p.Firing() == nil {
		return text
	}
	add := func(s string) {
		if s != "" {
			text += "\n" + s
		}
	}
	for _, f := range facts {
		switch {
		case f.Why != "": // Unplaced has it
		case f.Name != p.AlertName || f.Target != p.Target:
			add("Also firing: " + report.AlertLine(f.line()))
		case f.About() != "":
			add("The alert is about " + f.About())
		}
	}
	add(report.Unplaced(p.Unplaced()))
	add(report.Omitted(p.Before, p.Truncated))
	return text
}

// many answers a notification with several targets.
func (a *answerer) many(ctx context.Context, p *alert.Payload, window time.Duration) error {
	ans, err := alertgroup.Run(ctx, p, alertgroup.Options{Pod: a.cluster.Pod,
		Investigate: func(ctx context.Context, t model.ResourceRef, f *model.FiringAlert) (*api.InvestigationResult, error) {
			return a.investigate(ctx, t, window, f)
		}})
	if err != nil {
		a.failed(ctx, p)
		return err
	}
	var old []topic
	known := map[string]report.Answered{}
	for _, c := range ans.Group.Causes {
		if e := a.earlier(causeKey(p, c.ID, c.Text)); e != nil {
			t := newTopic(e, c.Text, behind(c, ans.Results), groupFacts(p, c, ans.Results))
			old = append(old, t)
			known[c.ID] = t.answered()
		}
	}
	meta := ans.Results[0].Meta
	if n := len(old); n > 0 && n == len(ans.Group.Causes) && len(ans.Group.NotExplained) == 0 && ans.Group.Truncated == 0 {
		return a.point(ctx, p, old, func(answers []report.Answered) string {
			for i, c := range ans.Group.Causes {
				known[c.ID] = answers[i]
			}
			return report.Group(ans.Group, meta, known)
		})
	}
	link := ""
	if len(ans.Group.Causes) > 0 {
		link = a.link(ans.Group.Causes[0].Record)
	}
	if err := a.reply(ctx, p, report.Group(ans.Group, meta, known), link); err != nil {
		return err
	}
	for _, c := range ans.Group.Causes {
		key := causeKey(p, c.ID, c.Text)
		e := a.earlier(key)
		if e == nil {
			e = a.remember(key, c.Record, a.link(c.Record))
		}
		e.hear(a.now(), groupFacts(p, c, ans.Results))
		if b := behind(c, ans.Results); b.text != "" {
			e.behind = b
		}
	}
	if len(ans.Left) > 0 {
		return alert.Left(ans.Left)
	}
	return nil
}

// answered is the earlier answer, with what is new since then.
func (t topic) answered() report.Answered {
	out := t.Answered
	out.News = t.changed
	return out
}

// point answers with a short text that names the earlier answer. After enough of
// these, a Slack channel gets only what it was not told yet, and nothing when
// there is no such thing. An incident in PagerDuty always gets its own note.
func (a *answerer) point(ctx context.Context, p *alert.Payload, old []topic, text func([]report.Answered) string) error {
	slack, now := channel(p) == "slack", a.now()
	all := func(f func(topic) bool) bool {
		return !slices.ContainsFunc(old, func(t topic) bool { return !f(t) })
	}
	enough := slack && all(func(t topic) bool { return t.pointers >= maxPointers && !t.unrelated })
	named := slack && all(func(t topic) bool { return t.recent(now, t.facts) && !t.unrelated })
	// Nobody knows what the sender cut off, so that is never old.
	if p.Truncated == 0 && (enough || named) && all(func(t topic) bool { return !t.new() }) {
		slog.Info("alert says nothing new about a cause that was answered, no further answer", "target", p.Target.String(), "record", old[0].Record)
		return nil
	}
	var known []report.Answered
	var brief []string
	for _, t := range old {
		k := t.answered()
		if slack && t.pointers+1 >= maxPointers {
			k.Until = k.At.Add(sameCause)
		}
		known = append(known, k)
		if t.new() {
			brief = append(brief, report.Brief(t.text, k, t.unnamed))
		}
	}
	msg := strings.Join(brief, "\n\n")
	if !enough || msg == "" {
		msg = text(known)
	} else if more := report.Omitted(p.Before, p.Truncated); more != "" {
		msg += "\n" + more
	}
	// Only what arrived counts.
	if err := a.reply(ctx, p, msg, old[0].Link); err != nil {
		return err
	}
	for _, t := range old {
		t.pointers++
		facts := t.facts
		if enough {
			facts = slices.DeleteFunc(slices.Clone(facts), func(f affected) bool {
				return t.heard[f.target()] == nil && !slices.Contains(report.Named(t.unnamed), f.line())
			})
		}
		t.hear(now, facts)
		if t.behind.text != "" {
			t.explained.behind = t.behind
		}
	}
	return nil
}

func (a *answerer) reply(ctx context.Context, p *alert.Payload, text, link string) error {
	where, err := a.send(ctx, p, text, link)
	if errors.Is(err, reply.ErrNowhere) {
		slog.Info("alert investigated, no reply channel configured", "target", p.Target.String())
		return nil
	}
	if err == nil {
		slog.Info("alert answered", "target", p.Target.String(), "where", where)
	}
	return err
}

// failed tells the person or channel that asked, so that nobody waits for nothing.
// The investigation may have failed because its time ran out.
func (a *answerer) failed(ctx context.Context, p *alert.Payload) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	text := report.Failed(p.Firing(), p.Target)
	if n := len(p.Targets()) - 1; n > 0 {
		text += fmt.Sprintf("\nThe same holds for the %d other target(s) of the notification.", n)
	}
	if _, err := a.send(rctx, p, text, ""); err != nil && !errors.Is(err, reply.ErrNowhere) {
		slog.Warn("reply not sent", "error", err)
	}
}

func (a *answerer) earlier(key string) *explained {
	now := a.now()
	for k, e := range a.said {
		if now.Sub(e.At) >= sameCause {
			delete(a.said, k)
		}
	}
	return a.said[key]
}

func (a *answerer) remember(key, record, link string) *explained {
	e := &explained{Answered: report.Answered{At: a.now(), Record: record, Link: link}, heard: map[string]*heard{}}
	a.said[key] = e
	return e
}

// causeKey has the text of the cause too: a webhook that refuses pods and one
// that does not answer are two causes with one name.
func causeKey(p *alert.Payload, id, text string) string {
	return channel(p) + " " + id + " " + steady(text)
}

func (a *answerer) link(record string) string {
	if record == "" {
		return ""
	}
	return report.Link(a.baseURL, &api.InvestigationResult{Meta: model.ResultMeta{RecordID: record}})
}

// channel is where the people read the answer. Who reads a PagerDuty incident has
// not seen the answer in Slack.
func channel(p *alert.Payload) string {
	if p.Kind == alert.PagerDuty {
		return "pagerduty"
	}
	return "slack"
}

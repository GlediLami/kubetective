package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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
	maxPointers = 5
)

// explained is a full answer that later alerts can point to.
type explained struct {
	report.Answered
	pointers int
}

// answerer investigates the alerts that serve receives, and replies. The worker
// of server.Alerts calls it one at a time, so it has no lock. What it remembers is
// gone after a restart. Then the full answer comes once more.
type answerer struct {
	investigate func(ctx context.Context, target model.ResourceRef, window time.Duration, a *model.FiringAlert) (*api.InvestigationResult, error)
	pod         func(ctx context.Context, ns, name string) (*corev1.Pod, error)
	send        func(ctx context.Context, p *alert.Payload, text, link string) (string, error)
	window      time.Duration
	baseURL     string
	now         func() time.Time

	said map[string]*explained // by channel and cause
}

func newAnswerer(answers *reply.Client, st config.Settings, baseURL, kubeconfig, kubeCtx string) *answerer {
	a := &answerer{send: answers.SendWithLink, window: 30 * time.Minute, baseURL: baseURL, now: time.Now, said: map[string]*explained{}, pod: podReader(kubeconfig, kubeCtx)}
	if d, err := time.ParseDuration(st.Since); err == nil && d > 0 {
		a.window = d
	}
	a.investigate = func(ctx context.Context, target model.ResourceRef, window time.Duration, f *model.FiringAlert) (*api.InvestigationResult, error) {
		return runInvestigationPipeline(ctx, target, window, investigateOptions{kubeconfig: kubeconfig, context: kubeCtx, alert: f})
	}
	return a
}

// podReader reads single pods, to find the ones of one workload.
func podReader(kubeconfig, kubeCtx string) func(context.Context, string, string) (*corev1.Pod, error) {
	return func(ctx context.Context, ns, name string) (*corev1.Pod, error) {
		choice, err := chooseCluster(kubeconfig, kubeCtx)
		if err != nil {
			return nil, err
		}
		client, _, err := k8scollect.Client(choice.kubeconfig, choice.context)
		if err != nil {
			return nil, err
		}
		return client.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	}
}

func (a *answerer) handle(ctx context.Context, p *alert.Payload) error {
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
		return a.reply(ctx, p, report.Plain(res), report.Link(a.baseURL, res))
	}
	key := channel(p) + " " + cause.Key()
	if old := a.earlier(key); old != nil {
		_, why := report.Explains(p.AlertName, res)
		if a.silent(p, []*explained{old}, why == report.OtherMatter) {
			return nil
		}
		return a.point(ctx, p, []*explained{old}, func() (string, string) { return report.Pointer(res, old.Answered), old.Link })
	}
	if err := a.reply(ctx, p, report.Plain(res), report.Link(a.baseURL, res)); err != nil {
		return err
	}
	a.remember(key, report.RecordName(res), report.Link(a.baseURL, res))
	return nil
}

// many answers a notification with several targets.
func (a *answerer) many(ctx context.Context, p *alert.Payload, window time.Duration) error {
	ans, err := alertgroup.Run(ctx, p, alertgroup.Options{Pod: a.pod,
		Investigate: func(ctx context.Context, t model.ResourceRef, f *model.FiringAlert) (*api.InvestigationResult, error) {
			return a.investigate(ctx, t, window, f)
		}})
	if err != nil {
		a.failed(ctx, p)
		return err
	}
	var old []*explained
	other := false // an alert is about another matter
	known := func() map[string]report.Answered {
		out := map[string]report.Answered{}
		for _, c := range ans.Group.Causes {
			if e := a.earlier(channel(p) + " " + c.ID); e != nil {
				out[c.ID] = e.Answered
			}
		}
		return out
	}
	for _, c := range ans.Group.Causes {
		if e := a.earlier(channel(p) + " " + c.ID); e != nil {
			old = append(old, e)
		}
		other = other || slices.ContainsFunc(c.Possible, func(g model.GroupedAlert) bool { return g.Reason == report.OtherMatter })
	}
	meta := ans.Results[0].Meta
	if n := len(old); n > 0 && n == len(ans.Group.Causes) && len(ans.Group.NotExplained) == 0 {
		if a.silent(p, old, other) {
			return nil
		}
		return a.point(ctx, p, old, func() (string, string) { return report.Group(ans.Group, meta, known()), old[0].Link })
	}
	link := ""
	if len(ans.Group.Causes) > 0 {
		link = a.link(ans.Group.Causes[0].Record)
	}
	before := known()
	if err := a.reply(ctx, p, report.Group(ans.Group, meta, before), link); err != nil {
		return err
	}
	for _, c := range ans.Group.Causes {
		if _, ok := before[c.ID]; !ok {
			a.remember(channel(p)+" "+c.ID, c.Record, a.link(c.Record))
		}
	}
	if len(ans.Left) > 0 {
		return alert.Left(ans.Left)
	}
	return nil
}

// point sends a short answer that names the earlier one.
func (a *answerer) point(ctx context.Context, p *alert.Payload, old []*explained, text func() (string, string)) error {
	for _, e := range old {
		e.pointers++
		if e.pointers == maxPointers && channel(p) == "slack" {
			e.Until = e.At.Add(sameCause)
		}
	}
	msg, link := text()
	return a.reply(ctx, p, msg, link)
}

// silent reports that the channel has seen enough pointers to these causes. An
// incident in PagerDuty always gets its own note.
func (a *answerer) silent(p *alert.Payload, old []*explained, other bool) bool {
	if other || channel(p) != "slack" || slices.ContainsFunc(old, func(e *explained) bool { return e.pointers < maxPointers }) {
		return false
	}
	slog.Info("alert has the same cause as earlier ones, no further answer", "target", p.Target.String(), "record", old[0].Record)
	return true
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

func (a *answerer) remember(key, record, link string) {
	a.said[key] = &explained{Answered: report.Answered{At: a.now(), Record: record, Link: link}}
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

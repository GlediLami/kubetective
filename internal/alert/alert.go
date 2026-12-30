// Package alert turns Alertmanager / PagerDuty / Grafana / Slack webhook payloads into an
// investigation request (roadmap v1.0 integration surfaces). It is inbound
// only: it parses a payload and extracts the Kubernetes target, so wiring a
// webhook costs zero API keys - the engine investigates with its existing
// cluster access, and the opt-in completion webhook reports back out.
//
// Payload support is best-effort by design: alert schemas vary between
// product versions, so extraction degrades to a readable error instead of
// guessing. See Parse and the per-provider sections for the supported
// fields.
package alert

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// Kind is a supported alert provider.
type Kind string

const (
	PagerDuty    Kind = "pagerduty"
	Grafana      Kind = "grafana"
	Slack        Kind = "slack"
	Alertmanager Kind = "alertmanager"
)

// ErrNoTarget is returned when a well-formed payload carries no Kubernetes
// target to investigate.
var ErrNoTarget = errors.New("no Kubernetes target in payload")

// ErrNotFiring is returned for notifications that report no new problem:
// resolved alerts, acknowledgements, notes and test pings. Investigating those
// would find a healthy cluster, and a note of our own would start a loop.
var ErrNotFiring = errors.New("the notification reports no firing alert")

// Payload is the parsed investigation seed.
type Payload struct {
	Kind        Kind
	Title       string
	Description string
	Target      model.ResourceRef
	Window      time.Duration // 0 = caller default
	SourceID    string        // provider-side alert identifier, if any
	AlertName   string        // name of the alert rule, to find its message in a channel
	ResponseURL string        // where a Slack slash command wants its answer
	// Alerts are all firing alerts of the notification, each name and target
	// once. Target is the one of these that comes first.
	Alerts []Single
	// Truncated counts alerts that the sender left out of the notification.
	Truncated int
	// Before counts alerts that were taken out, because they were investigated a
	// moment ago.
	Before int
	// Print tells the alerts of a payload without a list apart.
	Print string
}

// Single is one alert of a notification. Its target is empty when it names none.
type Single struct {
	Name   string
	Target model.ResourceRef
	// Host is set for an alert about a machine whose node the labels do not name.
	// Until the cluster was asked, Target has only what the labels say.
	Host Host
	// Why says why an alert about a node has no target.
	Why string
	// Severity is the label of that name in lower case, and can be anything.
	Severity string
	// Since is when the last of them began to fire. It is zero when the sender does
	// not say it.
	Since time.Time
	// Series are the alerts with this name and target, such as one for each disk of a
	// node.
	Series []Series
}

// Series is one alert of the sender, with labels of its own.
type Series struct {
	ID string // the same for the same labels, or "" when it is not known
	// Since is when it began to fire. For the same series, a later time than before
	// means that it was resolved in between.
	Since time.Time
	About string // the label that tells it from the others, cleaned for display
}

// All are the series, at least one.
func (s Single) All() []Series {
	if len(s.Series) == 0 {
		return []Series{{Since: s.Since}}
	}
	return s.Series
}

// About names what the series are about, such as the disks.
func (s Single) About() string {
	var out []string
	for _, x := range s.Series {
		if x.About != "" && !slices.Contains(out, x.About) {
			out = append(out, x.About)
		}
	}
	if more := len(out) - maxAbout; more > 0 {
		out = append(out[:maxAbout], fmt.Sprintf("%d more", more))
	}
	return strings.Join(out, ", ")
}

const maxAbout = 8

// aboutOf has the labels that tell the alerts about one target apart for a reader.
// The container of an alert about a node is the exporter.
func aboutOf(labels map[string]any, node bool) string {
	var out []string
	add := func(name string, keys ...string) {
		for _, k := range keys {
			if v, _ := labels[k].(string); v != "" {
				if !strings.Contains(v, "kube-state-metrics") {
					out = append(out, name+" "+displayName(v))
				}
				return
			}
		}
	}
	if !node {
		add("container", "exported_container", "container")
		add("claim", "persistentvolumeclaim")
	}
	add("mountpoint", "mountpoint")
	add("device", "device")
	return strings.Join(out, " and ")
}

// identity is a hash of the labels, for every sender the same way. A label that can
// change while the alert goes on is left out: the severity, the replica of Prometheus,
// and the address of a kube-state-metrics that restarted.
func identity(labels map[string]any) string {
	text := func(k string) string { s, _ := labels[k].(string); return s }
	exporter := strings.Contains(text("job")+text("pod"), "kube-state-metrics")
	h := sha256.New()
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		switch {
		case k == "severity", k == "prometheus", k == "prometheus_replica",
			exporter && (k == "instance" || k == "pod" && strings.Contains(text(k), "kube-state-metrics")):
			continue
		}
		fmt.Fprintf(h, "%q=%q\n", k, fmt.Sprint(labels[k]))
	}
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// merge adds a series, and keeps the highest severity.
func (s *Single) merge(a labelAlert, node bool) {
	sev, _ := a.Labels["severity"].(string)
	if sev = strings.ToLower(strings.TrimSpace(sev)); s.Severity == "" || Higher(sev, s.Severity) {
		s.Severity = sev
	}
	x := Series{ID: identity(a.Labels), About: aboutOf(a.Labels, node)}
	// A time that cannot be read is like none.
	if t, err := time.Parse(time.RFC3339, a.StartsAt); err == nil {
		x.Since = t
	}
	if x.Since.After(s.Since) {
		s.Since = x.Since
	}
	i := slices.IndexFunc(s.Series, func(o Series) bool { return o.ID == x.ID })
	if i < 0 {
		s.Series = append(s.Series, x)
	} else if x.Since.After(s.Series[i].Since) {
		s.Series[i].Since = x.Since
	}
}

var severities = map[string]int{"none": 1, "info": 1, "warn": 2, "warning": 2, "high": 3, "error": 3, "critical": 4, "page": 4}

// Higher reports whether a severity label is above the ones before. A label that
// nobody can place counts as higher when it is new.
func Higher(now string, before ...string) bool {
	if now == "" || slices.Contains(before, now) {
		return false
	}
	return severities[now] == 0 || !slices.ContainsFunc(before, func(b string) bool { return severities[b] >= severities[now] })
}

// Left are the targets of a notification that was answered without them, because
// one answer has a limit. They should be looked at when the alert repeats.
type Left []model.ResourceRef

func (l Left) Error() string {
	return fmt.Sprintf("%d target(s) of the notification were not looked at", len(l))
}

// Unsure is an answer that was sent, and whose receipt never came, such as when the
// server stops at that moment. Nobody here knows whether it was posted.
type Unsure struct{ Err error }

func (u Unsure) Error() string { return u.Err.Error() }
func (u Unsure) Unwrap() error { return u.Err }

// Targets returns every target once, a workload before a bare namespace.
func (p *Payload) Targets() []model.ResourceRef {
	if len(p.Alerts) == 0 {
		return []model.ResourceRef{p.Target}
	}
	var out, wide []model.ResourceRef
	seen := map[model.ResourceRef]bool{}
	for _, a := range p.Alerts {
		switch {
		case a.Target.Name == "" || seen[a.Target]:
		case a.Target.Kind == "namespace":
			wide = append(wide, a.Target)
		default:
			out = append(out, a.Target)
		}
		seen[a.Target] = true
	}
	if out = append(out, wide...); len(out) == 0 {
		return []model.ResourceRef{p.Target} // it came from the title
	}
	return out
}

// Without takes out the alerts that are old. It changes nothing and returns false
// when no alert with a target would be left.
func (p *Payload) Without(old func(Single) bool) bool {
	var left []Single
	for _, a := range p.Alerts {
		if !old(a) {
			left = append(left, a)
		}
	}
	if !slices.ContainsFunc(left, func(a Single) bool { return a.Target.Name != "" }) {
		return false
	}
	if len(left) == len(p.Alerts) {
		return true
	}
	p.Before += len(p.Alerts) - len(left)
	p.Alerts = left
	p.pick()
	return true
}

// pick takes the first target and the name of its alert.
func (p *Payload) pick() {
	p.Target = p.Targets()[0]
	for _, a := range p.Alerts {
		if a.Target == p.Target {
			p.AlertName = a.Name
			return
		}
	}
}

// Parse extracts an investigation seed from a provider webhook payload.
// The kind argument selects the parser; the payload self-describes by
// provider format (no extra configuration).
func Parse(kind Kind, body []byte) (*Payload, error) {
	var (
		p   *Payload
		err error
	)
	switch kind {
	case PagerDuty:
		p, err = parsePagerDuty(body)
	case Grafana:
		p, err = parseGrafana(body)
	case Slack:
		p, err = parseSlack(body)
	case Alertmanager:
		p, err = parseAlertmanager(body)
	default:
		return nil, fmt.Errorf("unknown alert type %q (want alertmanager, pagerduty, grafana, slack)", kind)
	}
	if err != nil {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Payload) validate() error {
	if why := p.lost(); why != "" && p.Target.Name == "" {
		return fmt.Errorf("%w: %s", ErrNoTarget, why)
	}
	if !isName(p.Target.Name) && !isHost(p.Target) || p.Target.Namespace != "" && !isName(p.Target.Namespace) {
		return ErrNoTarget
	}
	return nil
}

// isName reports whether a Kubernetes object can have this name. A target goes
// to a terminal and into chats, and whoever raises an alert chooses it.
func isName(s string) bool { return nameRE.MatchString(s) }

// --- Alertmanager -----------------------------------------------------------
//
// Supported: the webhook_configs payload, version 4. One notification can hold
// a whole group of alerts. Target is the first firing one with a Kubernetes
// target, and Alerts has all of them.

type alertmanagerWebhook struct {
	Version      string         `json:"version"`
	GroupKey     string         `json:"groupKey"`
	Truncated    int            `json:"truncatedAlerts"`
	Status       string         `json:"status"`
	CommonLabels map[string]any `json:"commonLabels"`
	Alerts       []labelAlert   `json:"alerts"`
}

// labelAlert is one alert of a group. Grafana's unified alerting uses the
// format of Alertmanager here.
type labelAlert struct {
	Status      string         `json:"status"`
	Labels      map[string]any `json:"labels"`
	Annotations map[string]any `json:"annotations"`
	Fingerprint string         `json:"fingerprint"`
	StartsAt    string         `json:"startsAt"`
}

func parseAlertmanager(body []byte) (*Payload, error) {
	p := &Payload{Kind: Alertmanager}
	var w alertmanagerWebhook
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, fmt.Errorf("alertmanager payload: %w", err)
	}
	if len(w.Alerts) == 0 {
		return nil, errors.New("alertmanager payload: no alerts[] found")
	}
	p.SourceID, p.Truncated = w.GroupKey, max(w.Truncated, 0)
	if err := p.fromAlerts(w.Alerts); err != nil {
		return nil, err
	}
	p.Title = firstNonEmpty(p.Title, p.AlertName)
	return p, nil
}

// fromAlerts fills the payload from the first firing alert that names a
// target, a workload before a bare namespace.
func (p *Payload) fromAlerts(alerts []labelAlert) error {
	type kind struct {
		name   string
		target model.ResourceRef
		host   Host
		why    string
	}
	firing, seen := false, map[kind]int{}
	for _, a := range alerts {
		if strings.EqualFold(a.Status, "resolved") {
			continue
		}
		firing = true
		ref, ok := targetFromLabels(a.Labels)
		m := machineOf(a.Labels)
		one := Single{Target: ref, Host: m.host, Why: m.why}
		one.Name, _ = a.Labels["alertname"].(string)
		same := kind{one.Name, one.Target, one.Host, one.Why}
		i, dup := seen[same]
		if !dup {
			i = len(p.Alerts)
			seen[same] = i
			p.Alerts = append(p.Alerts, one)
		}
		p.Alerts[i].merge(a, ref.Kind == "node" || m.about)
		if ok && (p.Target.Name == "" || (p.Target.Kind == "namespace" && ref.Kind != "namespace")) {
			p.Target = ref
			p.AlertName, _ = a.Labels["alertname"].(string)
			p.Description, _ = a.Annotations["summary"].(string)
		}
		if p.AlertName == "" {
			p.AlertName, _ = a.Labels["alertname"].(string)
		}
	}
	if !firing {
		return ErrNotFiring
	}
	return nil
}

// --- PagerDuty -------------------------------------------------------------
//
// Supported: the v2 webhook firehose shape (event_type incident.*) and the
// Events API v2 push shape. The Kubernetes target is read from, in order:
//
//   data.incident.title                 e.g. "pod checkout-7f84c9 in CrashLoopBackOff"
//   data.incident.impacted_services[].  "checkout" (pod or deployment name)
//   data.service.summary
//   event.data.details.{pod,namespace}  custom k8s source fields
//   data.incident.trigger_summary_data.subject
//
// Titles are the most reliable carrier for an on-call workflow, so they win
// over service names.

type pdWebhook struct {
	Event json.RawMessage `json:"event"`
	Data  struct {
		Incident struct {
			ID                 string         `json:"id"`
			Title              string         `json:"title"`
			TriggerSummaryData map[string]any `json:"trigger_summary_data"`
			ImpactedServices   []struct {
				Summary string `json:"summary"`
			} `json:"impacted_services"`
		} `json:"incident"`
		Service struct {
			Summary string `json:"summary"`
		} `json:"service"`
	} `json:"data"`
}

type pdEventV2 struct {
	Event struct {
		ID   string `json:"id"`
		Data struct {
			Details map[string]any `json:"details"`
		} `json:"data"`
	} `json:"event"`
}

type pdWebhookV3 struct {
	Event struct {
		EventType string `json:"event_type"`
		Data      struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Service struct {
				Summary string `json:"summary"`
			} `json:"service"`
		} `json:"data"`
	} `json:"event"`
}

func parsePagerDuty(body []byte) (*Payload, error) {
	p := &Payload{Kind: PagerDuty}
	var w pdWebhook
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, fmt.Errorf("pagerduty payload: %w", err)
	}
	// Webhooks v3: the event object carries its type and the incident itself.
	var v3 pdWebhookV3
	if json.Unmarshal(body, &v3) == nil && v3.Event.EventType != "" {
		if v3.Event.EventType != "incident.triggered" {
			return nil, ErrNotFiring
		}
		w.Data.Incident.ID = v3.Event.Data.ID
		w.Data.Incident.Title = v3.Event.Data.Title
		w.Data.Service.Summary = v3.Event.Data.Service.Summary
	}
	// The older shapes name the event in a string.
	var event string
	if json.Unmarshal(w.Event, &event) == nil && strings.HasPrefix(event, "incident.") &&
		event != "incident.triggered" && event != "incident.trigger" {
		return nil, ErrNotFiring
	}
	p.Title = strings.TrimSpace(w.Data.Incident.Title)
	p.AlertName = p.Title
	p.SourceID = firstNonEmpty(p.SourceID, w.Data.Incident.ID)

	if p.Title == "" {
		// No incident title: try the Events API *push* shape (event is an
		// object, not a string) which carries custom k8s details fields.
		var ev pdEventV2
		if err := json.Unmarshal(body, &ev); err == nil {
			p.SourceID = firstNonEmpty(p.SourceID, ev.Event.ID)
			p.fromLabels(ev.Event.Data.Details)
		}
	}

	var candidates []string
	if p.Title != "" {
		candidates = append(candidates, p.Title)
	}
	if len(w.Data.Incident.ImpactedServices) > 0 {
		candidates = append(candidates, w.Data.Incident.ImpactedServices[0].Summary)
	}
	if w.Data.Service.Summary != "" {
		candidates = append(candidates, w.Data.Service.Summary)
	}
	if s, ok := w.Data.Incident.TriggerSummaryData["subject"].(string); ok && s != "" {
		candidates = append(candidates, s)
	}
	if (p.Target == model.ResourceRef{}) && p.lost() == "" {
		for _, c := range candidates {
			if ref, ok := targetFromText(c); ok {
				p.Target = ref
				break
			}
		}
	}
	return p, nil
}

// --- Grafana ---------------------------------------------------------------
//
// Supported: the legacy notification webhook (title/state/evalMatches) and
// the unified alerting webhook (title/state/alerts[].labels). Kubernetes
// labels are the primary target source:
//
//   kubernetes_pod_name / pod          -> pod target
//   kubernetes_deployment_name / deployment_name / deployment / workload
//   kubernetes_namespace_name / namespace -> namespace (or scopes the above)
//
// evalMatches[].tags and alerts[].labels are scanned in order; the first
// label set with a workload keeps it. ruleName/text fall back to free-text
// target extraction.

type grafanaLegacy struct {
	Title       string `json:"title"`
	State       string `json:"state"`
	Message     string `json:"message"`
	RuleName    string `json:"ruleName"`
	RuleURL     string `json:"ruleUrl"`
	EvalMatches []struct {
		Tags map[string]any `json:"tags"`
	} `json:"evalMatches"`
}

type grafanaUnified struct {
	Title     string       `json:"title"`
	State     string       `json:"state"`
	Message   string       `json:"message"`
	RuleID    any          `json:"ruleId"` // a number in the legacy webhook
	Truncated int          `json:"truncatedAlerts"`
	Alerts    []labelAlert `json:"alerts"`
}

func parseGrafana(body []byte) (*Payload, error) {
	p := &Payload{Kind: Grafana}
	var un grafanaUnified
	if err := json.Unmarshal(body, &un); err != nil {
		return nil, fmt.Errorf("grafana payload: %w", err)
	}
	if len(un.Alerts) > 0 {
		p.Title = strings.TrimSpace(un.Title)
		p.SourceID, _ = un.RuleID.(string)
		p.Truncated = max(un.Truncated, 0)
		if err := p.fromAlerts(un.Alerts); err != nil {
			return nil, err
		}
		p.Description = firstNonEmpty(strings.TrimSpace(un.Message), p.Description)
		if (p.Target == model.ResourceRef{}) && p.lost() == "" {
			for _, c := range []string{un.Title, un.Message} {
				if ref, ok := targetFromText(c); ok {
					p.Target = ref
					for i := range p.Alerts {
						p.Alerts[i].Target = ref
					}
					break
				}
			}
		}
		return p, nil
	}
	var lg grafanaLegacy
	if err := json.Unmarshal(body, &lg); err != nil {
		return nil, fmt.Errorf("grafana payload: %w", err)
	}
	if lg.Title == "" && lg.State == "" {
		return nil, errors.New("grafana payload: neither unified alerts[] nor legacy title found")
	}
	if s := strings.ToLower(lg.State); s == "ok" || s == "paused" {
		return nil, ErrNotFiring
	}
	p.Title = strings.TrimSpace(lg.Title)
	p.AlertName = firstNonEmpty(lg.RuleName, p.Title)
	p.Description = strings.TrimSpace(lg.Message)
	if len(lg.EvalMatches) == 1 {
		p.fromLabels(lg.EvalMatches[0].Tags)
	} else if len(lg.EvalMatches) > 1 {
		var list []labelAlert
		for _, m := range lg.EvalMatches {
			labels := map[string]any{"alertname": p.AlertName}
			maps.Copy(labels, m.Tags)
			list = append(list, labelAlert{Labels: labels})
		}
		about := p.Description
		if err := p.fromAlerts(list); err != nil {
			return nil, err
		}
		p.Description = about
	}
	if (p.Target == model.ResourceRef{}) && p.lost() == "" {
		for _, c := range []string{lg.Title, lg.Message, lg.RuleName} {
			if ref, ok := targetFromText(c); ok {
				p.Target = ref
				break
			}
		}
	}
	return p, nil
}

// --- Slack ----------------------------------------------------------------
//
// Supported: the slash-command payload (what a /kubetective command posts)
// and the outgoing-webhook text shape. The command text is the argument
// string, e.g. "deployment/checkout since=2h"; the plain text shape carries
// the same string in "text". Read-only by construction: it only starts an
// investigation and never mutates the cluster without approval.

type slackCommand struct {
	Token       string `json:"token"`
	TeamDomain  string `json:"team_domain"`
	UserName    string `json:"user_name"`
	Command     string `json:"command"`
	Text        string `json:"text"`
	TriggerID   string `json:"trigger_id"`
	ResponseURL string `json:"response_url"`
}

func parseSlack(body []byte) (*Payload, error) {
	p := &Payload{Kind: Slack}
	var sc slackCommand
	if err := json.Unmarshal(body, &sc); err != nil {
		return nil, fmt.Errorf("slack payload: %w", err)
	}
	text := strings.TrimSpace(sc.Text)
	if sc.UserName == "" && text == "" {
		return nil, fmt.Errorf("slack payload: no command text found")
	}
	p.Description = text
	p.SourceID = firstNonEmpty(sc.TriggerID, sc.TeamDomain)
	p.ResponseURL = sc.ResponseURL
	ref, ok := targetFromText(text)
	if !ok {
		if token, single := singleToken(text); single {
			ref = model.ResourceRef{Kind: "pod", Name: token}
			ok = true
		}
	}
	if !ok {
		return p, nil // ErrNoTarget via validate: no workload in the text
	}
	p.Target = ref
	if since := sinceFromText(text); since > 0 {
		p.Window = since
	}
	return p, nil
}

// --- shared extraction helpers ---------------------------------------------

// labelKeys are ordered so workload kinds win over namespace-only targets.
type labelHint struct {
	key string
	typ string
}

var labelKeys = []labelHint{
	// Prometheus renames a label of the metric to exported_* when it clashes
	// with a label of the scrape target. Then "pod" is the exporter itself.
	{"exported_pod", "pod"},
	{"kubernetes_pod_name", "pod"},
	{"pod_name", "pod"},
	{"pod", "pod"},
	{"kubernetes_deployment_name", "deployment"},
	{"deployment_name", "deployment"},
	{"deployment", "deployment"},
	{"workload", "deployment"},
	{"statefulset", "statefulset"},
	{"daemonset", "daemonset"},
	// "job" is the scrape job in Prometheus, so only these name a Job.
	{"job_name", "job"},
	{"cronjob", "cronjob"},
	{"exported_ingress", "ingress"},
	{"ingress", "ingress"},
	{"kubernetes_namespace_name", "namespace"},
	{"namespace", "namespace"},
}

// targetFromLabels resolves a Grafana-style label map to a target. A
// workload label wins and scopes the namespace into the 3-part target form
// (kind/ns/name) that incident records store; namespace alone yields a
// namespace-scoped investigation.
//
// The "pod" label can name the exporter that reported the problem. That is so
// when Prometheus had to rename the namespace of the metric, and for the
// controller metrics of kube-state-metrics, which have no pod of their own.
func targetFromLabels(labels map[string]any) (model.ResourceRef, bool) {
	if m := machineOf(labels); m.about {
		return m.target()
	}
	ns := ""
	for _, k := range []string{"exported_namespace", "kubernetes_namespace_name", "namespace"} {
		if ns == "" {
			ns, _ = labels[k].(string)
		}
	}
	if ns != "" && !isName(ns) {
		return model.ResourceRef{}, false // without it, another namespace would be investigated
	}
	exporter := false
	if s, _ := labels["exported_namespace"].(string); s != "" {
		exporter = true
	}
	if s, _ := labels["pod"].(string); strings.Contains(s, "kube-state-metrics") {
		for _, k := range []string{"deployment", "statefulset", "daemonset", "job_name", "cronjob"} {
			if c, _ := labels[k].(string); c != "" {
				exporter = true
			}
		}
	}
	for _, k := range labelKeys {
		if k.typ == "namespace" || (k.key == "pod" && exporter) {
			continue
		}
		if s, ok := labels[k.key].(string); ok && isName(s) {
			return model.ResourceRef{Kind: k.typ, Namespace: ns, Name: s}, true
		}
	}
	if ns != "" {
		return model.ResourceRef{Kind: "namespace", Namespace: ns, Name: ns}, true
	}
	return model.ResourceRef{}, false
}

// kindNameRE recognizes "deployment/checkout", "pod checkout-7f84c9" etc.
var (
	kindNsSlashRE = regexp.MustCompile(`(?:^|\s|\()((?i:deployment|pod|daemonset|statefulset|cronjob|job|service|pvc|hpa))/([a-z0-9][a-z0-9-]{0,62})/([a-z0-9][a-z0-9.-]{0,63})`)
	nsTextRE      = regexp.MustCompile(`(?:^|\s)(?:namespace|ns)\s*=\s*([a-z0-9][a-z0-9-]{0,62})|(?:^|\s)(?:-n|--namespace)\s+([a-z0-9][a-z0-9-]{0,62})|\sin\s+namespace\s+([a-z0-9][a-z0-9-]{0,62})`)
	kindSlashRE   = regexp.MustCompile(`(?:^|\s|\()((?i:deployment|pod|daemonset|statefulset|cronjob|job|service|pvc|hpa|node))/([a-z0-9][a-z0-9.-]{0,252})`)
	nodeSpaceRE   = regexp.MustCompile(`(?:^|\s|\()(?i:node)\s+([a-z0-9][a-z0-9.-]{0,252})`)
	kindSpaceRE   = regexp.MustCompile(`(?:^|\s|\()((?i:deployment|pod|daemonset|statefulset|service))\s+([a-z0-9][a-z0-9.-]{0,63})`)
	barePodRE     = regexp.MustCompile(`(?:^|\s|\()([a-z0-9][a-z0-9.-]{0,63})`)
	nameRE        = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
)

// notNames are words that follow a kind in a sentence ("pod is crashing").
var notNames = map[string]bool{
	"is": true, "are": true, "was": true, "has": true, "had": true, "not": true, "in": true, "on": true,
	"of": true, "for": true, "to": true, "and": true, "or": true, "at": true, "with": true, "from": true,
	"down": true, "unavailable": true, "failed": true, "failing": true, "failure": true, "error": true, "errors": true,
	"restarted": true, "restarting": true, "restarts": true, "crashed": true, "crashing": true, "evicted": true,
	"pending": true, "stuck": true, "unhealthy": true, "replicas": true, "rollout": true,
}

// targetFromText recognizes a k8s-style kind/name in free text. The bare
// name fallback is deliberately conservative: a name must look generated
// (contain a hyphen or a digit, and not start with a digit like "5xx") so prose words like "back" or "now" are not
// mistaken for pods. Structured command text (Slack) relaxes this to a
// single token, see parseSlack.
func targetFromText(text string) (model.ResourceRef, bool) {
	ref, ok := targetFromTextNoNS(text)
	if ok && ref.Namespace == "" && ref.Kind != "node" {
		ref.Namespace = namespaceFromText(text)
	}
	return ref, ok
}

// namespaceFromText finds "namespace=prod", "ns=prod", "-n prod" or
// "in namespace prod" in alert or command text.
func namespaceFromText(text string) string {
	for _, g := range nsTextRE.FindAllStringSubmatch(text, -1) {
		for _, v := range g[1:] {
			if v != "" {
				return v
			}
		}
	}
	return ""
}

func targetFromTextNoNS(text string) (model.ResourceRef, bool) {
	clean := func(s string) string { return strings.Trim(s, ".,;:!?") }
	if g := kindNsSlashRE.FindStringSubmatch(text); len(g) == 4 {
		return model.ResourceRef{Kind: strings.ToLower(g[1]), Namespace: g[2], Name: clean(g[3])}, true
	}
	if g := kindSlashRE.FindStringSubmatch(text); len(g) == 3 {
		return model.ResourceRef{Kind: strings.ToLower(g[1]), Name: clean(g[2])}, true
	}
	// A word after "node" is a name only when it looks like one ("node exporter").
	if g := nodeSpaceRE.FindStringSubmatch(text); g != nil && strings.ContainsAny(clean(g[1]), "-.0123456789") {
		return model.ResourceRef{Kind: "node", Name: clean(g[1])}, true
	}
	for _, g := range kindSpaceRE.FindAllStringSubmatch(text, -1) {
		if name := clean(g[2]); !notNames[name] {
			return model.ResourceRef{Kind: strings.ToLower(g[1]), Name: name}, true
		}
	}
	if m := barePodRE.FindStringSubmatch(text); len(m) == 2 {
		name := clean(m[1])
		if strings.ContainsAny(name, "-0123456789") && name[0] > '9' {
			return model.ResourceRef{Kind: "pod", Name: name}, true
		}
	}
	return model.ResourceRef{}, false
}

// singleToken reports whether text is exactly one resource name (no spaces),
// e.g. a Slack command argument like "checkout" or "shop-7f8842".
func singleToken(text string) (string, bool) {
	t := strings.TrimSpace(text)
	if !nameRE.MatchString(t) {
		return "", false
	}
	return t, true
}

// sinceFromText extracts "since=2h" / "since = 30m" durations from command
// text, mirroring the CLI flag grammar.
var sinceRE = regexp.MustCompile(`since\s*=\s*(\d+(?:\.\d+)?)([mhd])`)

func sinceFromText(text string) time.Duration {
	m := sinceRE.FindStringSubmatch(text)
	if len(m) != 3 {
		return 0
	}
	days := m[2] == "d" // time.ParseDuration has no days
	if days {
		m[2] = "h"
	}
	d, err := time.ParseDuration(m[1] + m[2])
	if err != nil {
		return 0
	}
	if days {
		d *= 24
	}
	return max(d, 0) // the product can overflow
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

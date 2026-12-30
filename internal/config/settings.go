// User settings loaded from ~/.kubetective/kubetective.yaml (roadmap v0.9).
//
// Precedence, from highest to lowest: CLI flag > environment variable >
// config file > built-in default. The config file replaces the env-var
// sprawl as the documented place to persist settings; env vars remain as
// overrides (e.g. for CI and containers) and the CLI flags stay the final
// word.
package config

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// LLMSettings groups the optional AI explainer options.
type LLMSettings struct {
	Model   string `yaml:"model,omitempty"`
	BaseURL string `yaml:"base_url,omitempty"`
	APIKey  string `yaml:"api_key,omitempty"`
}

// AlertSettings connects alerts to replies. Prefer the environment variables
// for the tokens.
type AlertSettings struct {
	// Token protects POST /v1/alerts/{provider}. Slack commands use the signing
	// secret instead. Without either the endpoint is off.
	Token              string `yaml:"token,omitempty"`
	SlackSigningSecret string `yaml:"slack_signing_secret,omitempty"`
	SlackToken         string `yaml:"slack_token,omitempty"`
	SlackChannel       string `yaml:"slack_channel,omitempty"`
	PagerDutyToken     string `yaml:"pagerduty_token,omitempty"`
	PagerDutyFrom      string `yaml:"pagerduty_from,omitempty"`
	// BaseURL is where people open the web console. Replies link to it.
	BaseURL string `yaml:"base_url,omitempty"`
}

// WithEnv overlays the environment variables. Values lose surrounding
// whitespace: a Kubernetes Secret made with echo ends in a newline, and with it
// no token matches and no header is valid.
func (a AlertSettings) WithEnv() AlertSettings {
	env := func(key string) string { return strings.TrimSpace(os.Getenv(key)) }
	return a.merge(AlertSettings{
		Token:              env("KUBETECTIVE_ALERT_TOKEN"),
		SlackSigningSecret: env("KUBETECTIVE_SLACK_SIGNING_SECRET"),
		SlackToken:         env("KUBETECTIVE_SLACK_TOKEN"),
		SlackChannel:       env("KUBETECTIVE_SLACK_CHANNEL"),
		PagerDutyToken:     env("KUBETECTIVE_PAGERDUTY_TOKEN"),
		PagerDutyFrom:      env("KUBETECTIVE_PAGERDUTY_FROM"),
		BaseURL:            env("KUBETECTIVE_BASE_URL"),
	})
}

func (a AlertSettings) merge(p AlertSettings) AlertSettings {
	a.Token = FirstNonEmpty(p.Token, a.Token)
	a.SlackSigningSecret = FirstNonEmpty(p.SlackSigningSecret, a.SlackSigningSecret)
	a.SlackToken = FirstNonEmpty(p.SlackToken, a.SlackToken)
	a.SlackChannel = FirstNonEmpty(p.SlackChannel, a.SlackChannel)
	a.PagerDutyToken = FirstNonEmpty(p.PagerDutyToken, a.PagerDutyToken)
	a.PagerDutyFrom = FirstNonEmpty(p.PagerDutyFrom, a.PagerDutyFrom)
	a.BaseURL = FirstNonEmpty(p.BaseURL, a.BaseURL)
	return a
}

var hostRE = regexp.MustCompile(`^(?:[A-Za-z0-9._-]+|\[[0-9A-Fa-f:.]+\])(?::[0-9]+)?$`)

// CheckedBaseURL returns BaseURL without a slash at the end, or an error when a
// link made from it would not work or would carry a password into a channel.
func (a AlertSettings) CheckedBaseURL() (string, error) {
	if a.BaseURL == "" {
		return "", nil
	}
	fail := func(why string) (string, error) {
		return "", fmt.Errorf("alerts.base_url (KUBETECTIVE_BASE_URL) %s", why)
	}
	u, err := url.Parse(a.BaseURL)
	switch {
	case err != nil:
		return fail("is not a URL") // the error would print a password
	case u.Scheme != "http" && u.Scheme != "https":
		return fail("must start with http:// or https://")
	case !hostRE.MatchString(u.Host):
		return fail("has no valid host")
	case u.User != nil:
		return fail("must not hold a user or a password")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return fail("must not have a query or a fragment")
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+u.EscapedPath(), "/"), nil
}

// ScanSettings decide which custom resources a scan calls not ready.
type ScanSettings struct {
	// Conditions name a condition type, or Kind/Type, and the status that is a
	// problem: "True", "False" or "ignore". They add to the default list.
	Conditions map[string]string `yaml:"conditions,omitempty"`
	// IgnoreKinds are not read, such as "backups.velero.io" or "*.example.com".
	IgnoreKinds []string `yaml:"ignore_kinds,omitempty"`
	// Grace is how long an object may be not ready, e.g. "10m".
	Grace string `yaml:"grace,omitempty"`
}

func (a ScanSettings) merge(p ScanSettings) ScanSettings {
	all := maps.Clone(a.Conditions)
	if all == nil {
		all = map[string]string{}
	}
	maps.Copy(all, p.Conditions)
	if len(all) > 0 {
		a.Conditions = all
	}
	if len(p.IgnoreKinds) > 0 {
		a.IgnoreKinds = p.IgnoreKinds
	}
	a.Grace = FirstNonEmpty(p.Grace, a.Grace)
	return a
}

// Settings is the user-facing configuration schema (kubetective.yaml).
type Settings struct {
	Kubeconfig    string      `yaml:"kubeconfig,omitempty"`
	Context       string      `yaml:"context,omitempty"`
	Namespace     string      `yaml:"namespace,omitempty"`
	Since         string      `yaml:"since,omitempty"` // duration, e.g. "30m"
	PrometheusURL string      `yaml:"prometheus_url,omitempty"`
	LokiURL       string      `yaml:"loki_url,omitempty"`
	GitRepo       string      `yaml:"git_repo,omitempty"`
	ClusterID     string      `yaml:"cluster_id,omitempty"`
	LLM           LLMSettings `yaml:"llm,omitempty"`
	ServerListen  string      `yaml:"server_listen,omitempty"`
	// Webhook fires on completed investigations (opt-in, HMAC-secured).
	WebhookURL    string `yaml:"webhook_url,omitempty"`
	WebhookSecret string `yaml:"webhook_secret,omitempty"`
	// Alerts answers alerts where they were raised.
	// Rules is a file, or a directory of files, with your own rules.
	Rules string `yaml:"rules,omitempty"`
	// OwnerKeys are the labels and annotations that name an owner.
	OwnerKeys []string `yaml:"owner_keys,omitempty"`
	// CertPercent is how much of its life a certificate has left when it counts as
	// urgent, from 1 to 90.
	CertPercent int                 `yaml:"certificate_percent,omitempty"`
	Scan        ScanSettings        `yaml:"scan,omitempty"`
	Alerts      AlertSettings       `yaml:"alerts,omitempty"`
	Clusters    map[string]Settings `yaml:"clusters,omitempty"` // per-context overrides (v0.9)
}

// ForContext returns the effective settings for a kubeconfig context: the
// top-level defaults with the per-context profile (clusters:<context>:)
// merged on top, field by field. An unknown or empty context yields the
// top-level settings unchanged. LLM groups merge per field too.
func (s Settings) ForContext(context string) Settings {
	profile, ok := s.Clusters[context]
	if !ok {
		return s
	}
	return s.merge(profile)
}

func (s Settings) merge(p Settings) Settings {
	s.Kubeconfig = FirstNonEmpty(p.Kubeconfig, s.Kubeconfig)
	s.Context = FirstNonEmpty(p.Context, s.Context)
	s.Namespace = FirstNonEmpty(p.Namespace, s.Namespace)
	s.Since = FirstNonEmpty(p.Since, s.Since)
	s.PrometheusURL = FirstNonEmpty(p.PrometheusURL, s.PrometheusURL)
	s.LokiURL = FirstNonEmpty(p.LokiURL, s.LokiURL)
	s.GitRepo = FirstNonEmpty(p.GitRepo, s.GitRepo)
	s.ClusterID = FirstNonEmpty(p.ClusterID, s.ClusterID)
	s.ServerListen = FirstNonEmpty(p.ServerListen, s.ServerListen)
	s.WebhookURL = FirstNonEmpty(p.WebhookURL, s.WebhookURL)
	s.WebhookSecret = FirstNonEmpty(p.WebhookSecret, s.WebhookSecret)
	s.Rules = FirstNonEmpty(p.Rules, s.Rules)
	if len(p.OwnerKeys) > 0 {
		s.OwnerKeys = p.OwnerKeys
	}
	if p.CertPercent != 0 {
		s.CertPercent = p.CertPercent
	}
	s.Scan = s.Scan.merge(p.Scan)
	s.Alerts = s.Alerts.merge(p.Alerts)
	s.LLM.Model = FirstNonEmpty(p.LLM.Model, s.LLM.Model)
	s.LLM.BaseURL = FirstNonEmpty(p.LLM.BaseURL, s.LLM.BaseURL)
	s.LLM.APIKey = FirstNonEmpty(p.LLM.APIKey, s.LLM.APIKey)
	return s
}

// CertPercentWithEnv returns KUBETECTIVE_CERTIFICATE_PERCENT, or else the value of
// the file. 0 means the default.
func (s Settings) CertPercentWithEnv() (int, error) {
	n, name := s.CertPercent, "certificate_percent"
	if v := strings.TrimSpace(os.Getenv("KUBETECTIVE_CERTIFICATE_PERCENT")); v != "" {
		var err error
		name = "KUBETECTIVE_CERTIFICATE_PERCENT"
		if n, err = strconv.Atoi(strings.TrimSuffix(v, "%")); err != nil {
			return 0, fmt.Errorf("%s must be a number from 1 to 90", name)
		}
	} else if n == 0 {
		return 0, nil
	}
	if n < 1 || n > 90 {
		return 0, fmt.Errorf("%s must be a number from 1 to 90", name)
	}
	return n, nil
}

// OwnerKeysWithEnv returns the keys of KUBETECTIVE_OWNER_KEYS, separated by
// commas, or else those of the file. Empty means the defaults.
func (s Settings) OwnerKeysWithEnv() []string {
	split := func(list []string) []string {
		var out []string
		for _, k := range list {
			if k = strings.TrimSpace(k); k != "" {
				out = append(out, k)
			}
		}
		return out
	}
	if keys := split(strings.Split(os.Getenv("KUBETECTIVE_OWNER_KEYS"), ",")); len(keys) > 0 {
		return keys
	}
	return split(s.OwnerKeys)
}

// SettingsPath returns the settings file location:
// $KUBETECTIVE_HOME/kubetective.yaml (default ~/.kubetective/kubetective.yaml).
func SettingsPath() string {
	return filepath.Join(DefaultDir(), "kubetective.yaml")
}

// LoadSettings reads kubetective.yaml; a missing file yields zero values
// (callers fall back to defaults / env / flags). A malformed file is an
// error so misconfiguration is loud, not silent.
func LoadSettings() (Settings, error) {
	var s Settings
	b, err := os.ReadFile(SettingsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return s, err
	}
	if err := yaml.Unmarshal(b, &s); err != nil {
		return s, err
	}
	return s, nil
}

// FirstNonEmpty returns the first non-empty of the given values: call with
// (flag, env, fromFile) to apply the documented precedence.
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSettingsPathHonorsHome(t *testing.T) {
	t.Setenv("KUBETECTIVE_HOME", "/tmp/kt-home-test")
	if got := SettingsPath(); got != filepath.Join("/tmp/kt-home-test", "kubetective.yaml") {
		t.Fatalf("SettingsPath = %q, want $KUBETECTIVE_HOME/kubetective.yaml", got)
	}
}

func TestLoadSettingsMissingFile(t *testing.T) {
	t.Setenv("KUBETECTIVE_HOME", t.TempDir())
	s, err := LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings on missing file: %v", err)
	}
	if s.PrometheusURL != "" || s.LokiURL != "" || s.Namespace != "" {
		t.Fatalf("expected zero settings for missing file, got %+v", s)
	}
}

func TestLoadSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBETECTIVE_HOME", dir)
	want := Settings{
		Kubeconfig:    "/k/cfg",
		Context:       "prod",
		Namespace:     "payments",
		Since:         "2h",
		PrometheusURL: "http://prom:9090",
		LokiURL:       "http://loki:3100",
		GitRepo:       "/code/manifests",
		ClusterID:     "cluster-prod",
		LLM:           LLMSettings{Model: "gpt-4o-mini", BaseURL: "http://llm:8000/v1"},
		ServerListen:  ":9090",
	}
	b, err := yaml.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(SettingsPath(), b, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if got.Context != "prod" || got.PrometheusURL != "http://prom:9090" || got.LLM.BaseURL != "http://llm:8000/v1" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestLoadSettingsMalformed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBETECTIVE_HOME", dir)
	if err := os.WriteFile(SettingsPath(), []byte("not: [valid: yaml"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSettings(); err == nil {
		t.Fatal("LoadSettings on malformed yaml must fail loudly")
	}
}

func TestFirstNonEmpty(t *testing.T) {
	if got := FirstNonEmpty("", "env", "file"); got != "env" {
		t.Fatalf("FirstNonEmpty = %q, want env (flag first wins over file)", got)
	}
	if got := FirstNonEmpty("flag", "env", "file"); got != "flag" {
		t.Fatalf("FirstNonEmpty = %q, want flag", got)
	}
	if got := FirstNonEmpty("", "", "file"); got != "file" {
		t.Fatalf("FirstNonEmpty = %q, want file", got)
	}
	if got := FirstNonEmpty("", "", ""); got != "" {
		t.Fatalf("FirstNonEmpty = %q, want empty", got)
	}
}

func TestForContextNoMatch(t *testing.T) {
	s := Settings{Namespace: "default", PrometheusURL: "http://prom:9090", Clusters: map[string]Settings{"prod": {Namespace: "payments"}}}
	got := s.ForContext("staging")
	if got.Namespace != "default" || got.PrometheusURL != "http://prom:9090" {
		t.Fatalf("ForContext(unknown) must return top-level unchanged, got %+v", got)
	}
}

func TestForContextMatches(t *testing.T) {
	s := Settings{
		Namespace:     "default",
		PrometheusURL: "http://prom:9090",
		ClusterID:     "top-id",
		LLM:           LLMSettings{Model: "gpt-4o-mini", BaseURL: "http://llm:8000/v1"},
		Clusters: map[string]Settings{
			"prod": {Namespace: "payments", LokiURL: "http://loki:3100", ClusterID: "prod-id", LLM: LLMSettings{Model: "llama3"}},
		},
	}
	got := s.ForContext("prod")
	if got.Namespace != "payments" {
		t.Fatalf("profile namespace = %q, want payments", got.Namespace)
	}
	if got.PrometheusURL != "http://prom:9090" {
		t.Fatalf("top-level prometheus must survive profile merge, got %q", got.PrometheusURL)
	}
	if got.LokiURL != "http://loki:3100" {
		t.Fatalf("profile loki = %q, want http://loki:3100", got.LokiURL)
	}
	if got.ClusterID != "prod-id" {
		t.Fatalf("profile cluster_id = %q, want prod-id", got.ClusterID)
	}
	if got.LLM.Model != "llama3" || got.LLM.BaseURL != "http://llm:8000/v1" {
		t.Fatalf("LLM must merge per field, got %+v", got.LLM)
	}
}

func TestForContextEmptyContext(t *testing.T) {
	s := Settings{Namespace: "default", Clusters: map[string]Settings{"prod": {Namespace: "payments"}}}
	if got := s.ForContext(""); got.Namespace != "default" {
		t.Fatalf("ForContext(\"\") must return top-level, got %+v", got)
	}
}

func TestLoadSettingsWithClusters(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KUBETECTIVE_HOME", dir)
	b := []byte("namespace: default\nclusters:\n  prod:\n    namespace: payments\n    loki_url: http://loki:3100\n")
	if err := os.WriteFile(SettingsPath(), b, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	got := s.ForContext("prod")
	if got.Namespace != "payments" || got.LokiURL != "http://loki:3100" {
		t.Fatalf("loaded profile merge mismatch: %+v", got)
	}
	if s.ForContext("other").Namespace != "default" {
		t.Fatal("non-matching context must keep top-level namespace")
	}
}

func TestAlertSettings(t *testing.T) {
	for _, k := range []string{"ALERT_TOKEN", "SLACK_SIGNING_SECRET", "SLACK_TOKEN", "SLACK_CHANNEL", "PAGERDUTY_TOKEN", "PAGERDUTY_FROM", "BASE_URL"} {
		t.Setenv("KUBETECTIVE_"+k, "")
	}
	if got := (AlertSettings{}).WithEnv(); got != (AlertSettings{}) {
		t.Fatalf("without settings = %+v, want empty", got)
	}
	var s Settings
	file := "alerts:\n  token: t\n  slack_signing_secret: sig\n  slack_token: st\n  slack_channel: C1\n  pagerduty_token: pt\n  pagerduty_from: a@example.com\n  base_url: https://kt.example.com\n" +
		"clusters:\n  prod:\n    alerts:\n      slack_channel: C2\n"
	if err := yaml.Unmarshal([]byte(file), &s); err != nil {
		t.Fatal(err)
	}
	want := AlertSettings{Token: "t", SlackSigningSecret: "sig", SlackToken: "st", SlackChannel: "C2", PagerDutyToken: "pt", PagerDutyFrom: "a@example.com", BaseURL: "https://kt.example.com"}
	if got := s.ForContext("prod").Alerts.WithEnv(); got != want {
		t.Errorf("profile merge = %+v, want %+v", got, want)
	}
	// Each variable must reach its own field, without the newline of a Secret.
	t.Setenv("KUBETECTIVE_ALERT_TOKEN", "1\n")
	t.Setenv("KUBETECTIVE_SLACK_SIGNING_SECRET", "2")
	t.Setenv("KUBETECTIVE_SLACK_TOKEN", "3")
	t.Setenv("KUBETECTIVE_SLACK_CHANNEL", "4")
	t.Setenv("KUBETECTIVE_PAGERDUTY_TOKEN", "5")
	t.Setenv("KUBETECTIVE_PAGERDUTY_FROM", "6")
	t.Setenv("KUBETECTIVE_BASE_URL", "7")
	want = AlertSettings{Token: "1", SlackSigningSecret: "2", SlackToken: "3", SlackChannel: "4", PagerDutyToken: "5", PagerDutyFrom: "6", BaseURL: "7"}
	if got := s.ForContext("prod").Alerts.WithEnv(); got != want {
		t.Errorf("environment = %+v, want %+v", got, want)
	}
}

func TestCheckedBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                             "",
		"https://kt.example.com":       "https://kt.example.com",
		"https://kt.example.com/":      "https://kt.example.com",
		"http://10.0.0.1:8080/kt/":     "http://10.0.0.1:8080/kt",
		"http://[::1]:8080":            "http://[::1]:8080",
		"HTTPS://kt.example.com/a%20b": "https://kt.example.com/a%20b",
	} {
		if got, err := (AlertSettings{BaseURL: in}).CheckedBaseURL(); err != nil || got != want {
			t.Errorf("%q = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"kt.example.com", "javascript:alert(1)", "ftp://kt.example.com", "https://", "https:///x",
		"https://me:hunter2@kt.example.com", "https://kt.example.com?x=1", "https://kt.example.com/#a", "https://a|b", "https://<!channel>",
		"https://me:hunter2@kt.example.com:port"} {
		_, err := (AlertSettings{BaseURL: in}).CheckedBaseURL()
		if err == nil {
			t.Errorf("%q accepted", in)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the error holds the password: %v", err)
		}
	}
}

func TestOwnerKeys(t *testing.T) {
	s := Settings{OwnerKeys: []string{"team", " squad "}, Clusters: map[string]Settings{"prod": {OwnerKeys: []string{"none"}}}}
	if got := strings.Join(s.OwnerKeysWithEnv(), ","); got != "team,squad" {
		t.Errorf("file: %q", got)
	}
	if got := strings.Join(s.ForContext("prod").OwnerKeysWithEnv(), ","); got != "none" {
		t.Errorf("profile: %q", got)
	}
	t.Setenv("KUBETECTIVE_OWNER_KEYS", "example.com/owner, contact,")
	if got := strings.Join(s.OwnerKeysWithEnv(), ","); got != "example.com/owner,contact" {
		t.Errorf("environment: %q", got)
	}
}

func TestCertPercent(t *testing.T) {
	s := Settings{CertPercent: 20, Clusters: map[string]Settings{"prod": {CertPercent: 5}}}
	if n, err := s.ForContext("prod").CertPercentWithEnv(); n != 5 || err != nil {
		t.Errorf("profile: %d, %v", n, err)
	}
	if n, err := (Settings{}).CertPercentWithEnv(); n != 0 || err != nil {
		t.Errorf("default: %d, %v", n, err)
	}
	for value, want := range map[string]int{"30": 30, "15%": 15, "0": 0, "91": 0, "soon": 0} {
		t.Setenv("KUBETECTIVE_CERTIFICATE_PERCENT", value)
		if n, err := s.CertPercentWithEnv(); n != want || (err == nil) != (want > 0) {
			t.Errorf("%s: %d, %v", value, n, err)
		}
	}
}

func TestScanSettings(t *testing.T) {
	t.Setenv("KUBETECTIVE_HOME", t.TempDir())
	text := `
scan:
  grace: 15m
  conditions: {ContinuousArchiving: false, Etcd/BackupReady: ignore}
  ignore_kinds: ["*.velero.io"]
clusters:
  prod:
    scan:
      conditions: {ContinuousArchiving: ignore}
`
	if err := os.WriteFile(SettingsPath(), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s.Scan.Conditions["ContinuousArchiving"] != "false" || s.Scan.Grace != "15m" {
		t.Errorf("settings = %+v", s.Scan)
	}
	prod := s.ForContext("prod").Scan
	if prod.Conditions["ContinuousArchiving"] != "ignore" || prod.Conditions["Etcd/BackupReady"] != "ignore" || len(prod.IgnoreKinds) != 1 {
		t.Errorf("prod = %+v", prod)
	}
	if s.Scan.Conditions["ContinuousArchiving"] != "false" {
		t.Error("the profile changed the defaults")
	}
}

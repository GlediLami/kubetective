package kubernetes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextNamespace(t *testing.T) {
	dir := t.TempDir()
	kc := filepath.Join(dir, "config")
	cfg := `apiVersion: v1
kind: Config
clusters:
- name: c
  cluster: {server: "https://127.0.0.1:6443"}
users:
- name: u
  user: {token: x}
contexts:
- name: with-ns
  context: {cluster: c, user: u, namespace: prod}
- name: no-ns
  context: {cluster: c, user: u}
current-context: with-ns
`
	if err := os.WriteFile(kc, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ContextNamespace(kc, ""); got != "prod" {
		t.Errorf("current context: got %q, want prod", got)
	}
	if got := ContextNamespace(kc, "no-ns"); got != "default" {
		t.Errorf("context without namespace: got %q, want default", got)
	}
	if got := ContextNamespace(filepath.Join(dir, "missing"), ""); got != "default" {
		t.Errorf("missing kubeconfig: got %q, want default", got)
	}
}

// In a pod, a wrong name must not turn into the cluster that the pod runs in.
func TestNamedClusterNeverBecomesTheInClusterOne(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KUBECONFIG", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	missing := filepath.Join(dir, "missing")
	if name, err := ResolveContext("", ""); name != "" || err != nil {
		t.Errorf("nothing named: %q, %v", name, err)
	}
	for _, c := range []struct{ kubeconfig, context, env, want string }{
		{"", "staging", "", `context "staging" is not in the kubeconfig (it has none)`},
		{missing, "", "", "missing"},
		{"", "", missing, "check --kubeconfig and KUBECONFIG"},
		{"no-current", "", "", "choose one with --context (it has a, b)"},
		{"no-current", "c", "", `context "c" is not in the kubeconfig (it has a, b)`},
		{"bad-current", "", "", `the current context "gone" is not in the kubeconfig`},
		{"no-server", "a", "", `context "a"`},
	} {
		t.Setenv("KUBECONFIG", c.env)
		for name, text := range map[string]string{
			"no-current":  `{"contexts":[{"name":"a","context":{"cluster":"x"}},{"name":"b","context":{"cluster":"x"}}],"clusters":[{"name":"x","cluster":{"server":"http://127.0.0.1:1"}}]}`,
			"bad-current": `{"current-context":"gone","contexts":[{"name":"a","context":{"cluster":"x"}}]}`,
			"no-server":   `{"contexts":[{"name":"a","context":{"cluster":"x"}}]}`,
		} {
			if c.kubeconfig == name {
				c.kubeconfig = filepath.Join(dir, name)
				if err := os.WriteFile(c.kubeconfig, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		_, cfg, err := Client(c.kubeconfig, c.context)
		if err == nil {
			t.Errorf("%+v connects to %s", c, cfg.Host)
		} else if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

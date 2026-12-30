package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/report"
)

// oneNamespace is a cluster with Argo CD, for an account with rights in prod only.
// Without apps, the account may not read those of Argo CD. With them, it may not
// read logs, because the last line of a log makes the crash itself the top cause.
func oneNamespace(t *testing.T, w workload, apps ...*unstructured.Unstructured) string {
	t.Helper()
	h := apiHandler(w)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case p == "/apis/argoproj.io/v1alpha1":
			_, _ = rw.Write([]byte(`{"kind":"APIResourceList","groupVersion":"argoproj.io/v1alpha1","resources":[{"name":"applications","namespaced":true,"kind":"Application","verbs":["get","list"]}]}`))
		case strings.HasSuffix(p, "/applications") && len(apps) > 0:
			_ = json.NewEncoder(rw).Encode(map[string]any{"kind": "ApplicationList", "apiVersion": "argoproj.io/v1alpha1", "items": apps})
		case !(len(apps) > 0 && strings.HasSuffix(p, "/log")) && strings.Contains(p, "/namespaces/prod") || p == "/version" || strings.Count(p, "/") == 3 && !strings.HasPrefix(p, "/api/v1/"):
			h.ServeHTTP(rw, r) // discovery is open to everybody
		default:
			rw.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(rw, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"%s is forbidden"}`, p)
		}
	}))
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "kubeconfig")
	writeFile(t, path, fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"test","clusters":[{"name":"c","cluster":{"server":%q}}],"contexts":[{"name":"test","context":{"cluster":"c","namespace":"prod"}}]}`, srv.URL))
	return path
}

// An alert, an account with one namespace, and Argo CD: the parts of v1.6.1 in
// one answer.
func TestAlertWithOneNamespaceAndArgoCD(t *testing.T) {
	isolateAlertEnv(t)
	for name, c := range map[string]struct {
		alert      string
		w          workload
		apps       []*unstructured.Unstructured
		want       []string
		notChecked bool // Argo CD
	}{
		"not my namespace": {"HighLatency", healthy("a"), nil, []string{"HighLatency is firing.\ndeployment/payments/a: no verdict, the target could not be read\n", "deployments (access denied)"}, false}, // Argo CD is in "1 more"
		"healthy":          {"HighLatency", healthy("a"), nil, []string{"HighLatency is firing. No Kubernetes fault found on deployment/prod/a.\n"}, true},
		"broken":           {"KubeDeploymentReplicasMismatch", brokenImage("a"), nil, []string{"KubeDeploymentReplicasMismatch is firing.\n", "\nCause (", "Image pull failure"}, true},
		"changed by Argo CD": {"KubePodCrashLooping", crashing("a"), []*unstructured.Unstructured{argoApp("shop", "Degraded", "prod", "a")},
			[]string{"KubePodCrashLooping is firing.\n", "\nCause (", "Argo CD application shop deployed revision 9f2c1a7d 2 minutes before the failure"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			// Slack and PagerDuty often give no namespace. The context has it.
			p, err := alert.Parse(alert.Alertmanager, []byte(alertmanagerBody(c.alert, "a")))
			if err != nil {
				t.Fatal(err)
			}
			p.Target.Namespace = ""
			if name == "not my namespace" {
				p.Target.Namespace = "payments"
			}
			res, err := runInvestigationPipeline(context.Background(), p.Target, 30*time.Minute, investigateOptions{kubeconfig: oneNamespace(t, c.w, c.apps...), alert: p.Firing()})
			if err != nil {
				t.Fatal(err)
			}
			got := report.Plain(res)
			t.Logf("reply:\n%s\n\ngaps: %+v", got, res.EvidenceGaps)
			for _, want := range c.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q", want)
				}
			}
			_, line, _ := strings.Cut(got, "Not checked: ")
			line, _, _ = strings.Cut(line, "\n")
			want := 0
			if c.notChecked {
				want = 1
			}
			if n := strings.Count(line, "Argo CD (access denied)"); n != want {
				t.Errorf("Argo CD is %d times in %q, want %d", n, line, want)
			}
			if strings.Contains(got, "Flux") || strings.Contains(got, "failed: ") {
				t.Error("Flux is not installed, and errors do not belong in a reply")
			}
		})
	}
}

// The name of an EKS context holds an account number.
func TestAccountNumberStaysHere(t *testing.T) {
	const arn = "arn:aws:eks:eu-central-1:123456789012:cluster/shop"
	for name, c := range map[string]struct{ context, id, want string }{
		"eks context":     {arn, "", "\nCluster: shop\n"},
		"china":           {"arn:aws-cn:eks:cn-north-1:123456789012:cluster/shop", "", "\nCluster: shop\n"},
		"other context":   {"team/cluster/shop", "", ", application metrics\nRecord: "},
		"set by the user": {"test", arn, "\nCluster: " + arn + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			isolateAlertEnv(t)
			t.Setenv("KUBETECTIVE_CLUSTER_ID", c.id)
			var sent string
			hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				sent = string(b)
			}))
			defer hook.Close()
			t.Setenv("KUBETECTIVE_WEBHOOK_URL", hook.URL)
			srv := httptest.NewServer(apiHandler(healthy("a")))
			defer srv.Close()
			path := filepath.Join(t.TempDir(), "kubeconfig")
			writeFile(t, path, fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":%q,"clusters":[{"name":"c","cluster":{"server":%q}}],"contexts":[{"name":%q,"context":{"cluster":"c","namespace":"prod"}}]}`, c.context, srv.URL, c.context))
			p, err := alert.Parse(alert.Alertmanager, []byte(alertmanagerBody("HighLatency", "a")))
			if err != nil {
				t.Fatal(err)
			}
			res, err := runInvestigationPipeline(context.Background(), p.Target, 30*time.Minute, investigateOptions{kubeconfig: path, alert: p.Firing()})
			if err != nil {
				t.Fatal(err)
			}
			reply := report.Plain(res)
			if !strings.Contains(reply, c.want) {
				t.Errorf("missing %q:\n%s", c.want, reply)
			}
			var md strings.Builder
			if err := report.Markdown(&md, res); err != nil {
				t.Fatal(err)
			}
			if sent == "" {
				t.Error("the webhook was not called")
			}
			if c.id == "" && strings.Contains(reply+md.String()+sent, "123456789012") {
				t.Errorf("the account number is sent:\n%s\n%s\n%s", reply, md.String(), sent)
			}
			// The terminal and --format=json keep the full name.
			if full := res.Meta.Cluster; c.id == "" && full != c.context {
				t.Errorf("cluster = %q", full)
			}
		})
	}
}

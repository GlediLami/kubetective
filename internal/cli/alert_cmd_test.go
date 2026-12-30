package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

var noCRD = regexp.MustCompile(`fluxcd|argoproj|gateway\.networking|cert-manager`)

// apiHandler answers like a small cluster.
func apiHandler(ws ...workload) http.Handler {
	lists := map[string][]runtime.Object{}
	single := map[string]runtime.Object{}
	put := func(path, name string, o runtime.Object) {
		if kinds, _, err := scheme.Scheme.ObjectKinds(o); err == nil {
			o.GetObjectKind().SetGroupVersionKind(kinds[0]) // the dynamic client needs it
		}
		lists[path] = append(lists[path], o)
		single[path+"/"+name] = o
	}
	single["/api/v1/namespaces/prod"] = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod"}}
	var objs []runtime.Object
	for _, w := range ws {
		objs = append(objs, w.objects()...)
	}
	for _, o := range objs {
		switch o := o.(type) {
		case *appsv1.Deployment:
			put("/apis/apps/v1/namespaces/prod/deployments", o.Name, o)
		case *appsv1.ReplicaSet:
			put("/apis/apps/v1/namespaces/prod/replicasets", o.Name, o)
		case *corev1.Pod:
			put("/api/v1/namespaces/prod/pods", o.Name, o)
		case *corev1.Service:
			put("/api/v1/namespaces/prod/services", o.Name, o)
		case *corev1.Endpoints:
			put("/api/v1/namespaces/prod/endpoints", o.Name, o)
		}
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/log") {
			_, _ = rw.Write([]byte("GET /healthz 200"))
		} else if o, ok := single[r.URL.Path]; ok {
			_ = json.NewEncoder(rw).Encode(o)
		} else if items, ok := lists[r.URL.Path]; ok {
			_ = json.NewEncoder(rw).Encode(map[string]any{"items": items})
		} else if noCRD.MatchString(r.URL.Path) {
			http.NotFound(rw, r) // what a real server says without the CRD
		} else if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
			_, _ = rw.Write([]byte(`{"kind":"SelfSubjectAccessReview","apiVersion":"authorization.k8s.io/v1","status":{"allowed":true}}`))
		} else if r.URL.Path == "/version" {
			_, _ = rw.Write([]byte(`{"major":"1","minor":"34"}`))
		} else if strings.HasSuffix(r.URL.Path, "s") {
			_, _ = rw.Write([]byte(`{"items":[]}`))
		} else {
			rw.WriteHeader(http.StatusNotFound)
			_, _ = rw.Write([]byte(`{"kind":"Status","status":"Failure","reason":"NotFound","code":404,"message":"not found"}`))
		}
	})
}

// apiServer starts a small cluster and returns a kubeconfig for it.
func apiServer(t *testing.T, ws ...workload) string {
	t.Helper()
	srv := httptest.NewServer(apiHandler(ws...))
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "kubeconfig")
	cfg := fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"test","clusters":[{"name":"c","cluster":{"server":%q}}],"contexts":[{"name":"test","context":{"cluster":"c"}}]}`, srv.URL)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func alertmanagerBody(name, deployment string) string {
	return fmt.Sprintf(`{"alerts":[{"status":"firing","labels":{"alertname":%q,"namespace":"prod","deployment":%q}}]}`, name, deployment)
}

func isolateAlertEnv(t *testing.T) {
	t.Setenv("KUBETECTIVE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBECONFIG", "")
	for _, k := range []string{"PROMETHEUS", "LOKI_URL", "GIT_REPO", "CLUSTER_ID", "CONTEXT", "WEBHOOK_URL", "BASE_URL", "ALERT_TOKEN", "SLACK_SIGNING_SECRET", "SLACK_TOKEN", "SLACK_CHANNEL", "PAGERDUTY_TOKEN"} {
		t.Setenv("KUBETECTIVE_"+k, "")
	}
}

// The command and serve share this path: payload, live collectors, reply.
func TestAlertReplies(t *testing.T) {
	isolateAlertEnv(t)
	t.Setenv("KUBETECTIVE_CLUSTER_ID", "prod-eu")
	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusForbidden) }))
	defer denied.Close()
	for _, c := range []struct {
		name, alert string
		w           workload
		opts        investigateOptions
		want        []string
	}{
		{"healthy", "HighLatency", healthy("checkout"), investigateOptions{prometheusURL: denied.URL},
			[]string{"HighLatency is firing. No Kubernetes fault found on deployment/prod/checkout.\n", "Not checked: Prometheus (access denied), application metrics\n", "Cluster: prod-eu\nRecord: incident-"}},
		{"fits", "KubeDeploymentReplicasMismatch", brokenImage("checkout"), investigateOptions{prometheusURL: denied.URL},
			[]string{"KubeDeploymentReplicasMismatch is firing.\ndeployment/prod/checkout: ", "\nCause (", "Not checked: Prometheus (access denied)\n"}},
		{"does not fit", "CPUThrottlingHigh", brokenImage("checkout"), investigateOptions{}, []string{"CPUThrottlingHigh is firing.", "\nFound on the same workload and may not be why the alert fires ("}},
		{"unknown name", "HighLatency", brokenImage("checkout"), investigateOptions{}, []string{"\nFound on the same workload ("}},
		{"no such target", "HighLatency", healthy("other"), investigateOptions{}, []string{"HighLatency is firing.\ndeployment/checkout does not exist in namespace prod\n", "Cluster: prod-eu\n"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := alert.Parse(alert.Alertmanager, []byte(alertmanagerBody(c.alert, "checkout")))
			if err != nil {
				t.Fatal(err)
			}
			c.opts.kubeconfig, c.opts.alert = apiServer(t, c.w), p.Firing()
			res, err := runInvestigationPipeline(context.Background(), p.Target, 30*60*1e9, c.opts)
			if err != nil {
				t.Fatal(err)
			}
			got := report.Plain(res)
			t.Logf("reply:\n%s", got)
			for _, want := range c.want {
				if !strings.Contains(got, want) {
					t.Errorf("missing %q", want)
				}
			}
			if strings.Contains(got, "nothing is wrong") {
				t.Error("an alert fires and the reply says nothing is wrong")
			}
		})
	}
}

func TestAlertCommandNamesTheAlert(t *testing.T) {
	isolateAlertEnv(t)
	file := filepath.Join(t.TempDir(), "alert.json")
	if err := os.WriteFile(file, []byte(alertmanagerBody("HighLatency", "checkout")), 0o600); err != nil {
		t.Fatal(err)
	}
	kubeconfig := apiServer(t, healthy("checkout"))
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := newAlertCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"alertmanager", "--file", file, "--kubeconfig", kubeconfig}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run()
	t.Logf("output:\n%s", out)
	if err != nil || !strings.Contains(out, "HighLatency is firing. No Kubernetes fault found on deployment/prod/checkout.\n") ||
		!strings.Contains(out, "\nNOT CHECKED: Prometheus (not configured), application metrics\n") {
		t.Errorf("text: %v", err)
	}
	if out, err = run("--details"); err != nil || !strings.Contains(out, "ALERT\n  HighLatency is firing. No Kubernetes fault found on deployment/prod/checkout.\n  Not checked: Prometheus (not configured), application metrics\n") {
		t.Errorf("details: %v\n%s", err, out)
	}
	out, err = run("--format=json")
	var res api.InvestigationResult
	if jerr := json.Unmarshal([]byte(out), &res); err != nil || jerr != nil || res.Alert == nil || res.Alert.Name != "HighLatency" || res.Alert.Provider != "alertmanager" {
		t.Errorf("json: %v, %v, %+v", err, jerr, res.Alert)
	}
	t.Setenv("KUBETECTIVE_BASE_URL", "javascript:alert(1)")
	if _, err := run("--reply"); err == nil || !strings.Contains(err.Error(), "KUBETECTIVE_BASE_URL") {
		t.Errorf("a wrong base URL: %v", err)
	}
	if _, err := alertEndpoint(context.Background(), kubeconfig, ""); err == nil {
		t.Error("serve starts with a wrong base URL")
	}
}

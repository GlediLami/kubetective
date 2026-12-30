package cli

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/internal/server"
	"github.com/GlediLami/kubetective/pkg/api"
)

// Two rules look at the past of a pod: events whose trouble is over are no cause,
// and one restart is no failure. Together they must not hide a crash loop, and must
// not make a healthy pod broken.
func TestRestartsTogetherWithOldEvents(t *testing.T) {
	probeKill := func(d time.Duration) []*corev1.Event {
		a := event("once-abc12-x1", "Unhealthy", `Liveness probe failed: Get "http://10.0.0.1:8080/": context deadline exceeded`, 3)
		b := event("once-abc12-x1", "Killing", "Container app failed liveness probe, will be restarted", 1)
		b.Type = "Normal"
		a.LastTimestamp, b.LastTimestamp = ago(d), ago(d)
		return []*corev1.Event{a, b}
	}
	backOff := func(d time.Duration) []*corev1.Event {
		e := event("once-abc12-x1", "BackOff", "Back-off restarting failed container app in pod once", 4)
		e.LastTimestamp = ago(d)
		return []*corev1.Event{e}
	}
	for name, c := range map[string]struct {
		w         workload
		events    []*corev1.Event
		severity  model.Severity
		note      bool
		items     int
		restarted int
	}{
		"once, and it runs":              {restartedTimes(1, "Error", 1, 15*time.Minute, true), nil, model.SevInfo, true, 0, 1},
		"once, killed by its probe":      {restartedTimes(1, "Error", 137, 4*time.Minute, true), probeKill(5 * time.Minute), model.SevWarning, true, 0, 1},
		"once, and the events are old":   {restartedTimes(1, "Error", 137, 15*time.Minute, true), probeKill(16 * time.Minute), model.SevInfo, true, 0, 1},
		"again and again":                {restartedTimes(4, "Error", 1, 4*time.Minute, true), backOff(5 * time.Minute), model.SevWarning, false, 0, 1}, // it is ready since four minutes
		"never restarted, events only":   {healthy("once"), append(probeKill(16*time.Minute), backOff(16*time.Minute)...), model.SevInfo, false, 0, 0},
		"once, and not ready since then": {restartedTimes(1, "Error", 137, 4*time.Minute, false), probeKill(5 * time.Minute), model.SevHigh, false, 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			cl := onceCluster(c.w)
			for _, e := range c.events {
				if err := cl.Tracker().Add(e); err != nil {
					t.Fatal(err)
				}
			}
			inc := diagnose(t, cl, "deployment", "once").Incident
			if inc.Severity != c.severity || strings.Contains(inc.Note, "restarted once") != c.note || len(inc.Unexplained) > 0 {
				t.Errorf("investigate: %+v", inc)
			}
			r, err := scan.Run(context.Background(), cl, newEngine(k8scollect.New(cl)), scan.Options{Now: testNow})
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Items) != c.items || len(r.Restarted) != c.restarted {
				t.Errorf("scan: %+v\n%+v", r.Items, r.Restarted)
			}
		})
	}
}

// A node that was slow for a minute shows only in pods that restarted once. Nobody
// has to act on the workloads, and the node is still worth a look.
func TestRestartsOnOneNode(t *testing.T) {
	var objs []runtime.Object
	for _, n := range []string{"api", "web", "pay"} {
		w := restartedTimes(1, "Error", 137, 4*time.Minute, true)
		w.name = n
		a := event(n+"-abc12-x1", "Unhealthy", `Liveness probe failed: Get "http://10.0.0.1:8080/": context deadline exceeded`, 3)
		b := event(n+"-abc12-x1", "Killing", "Container app failed liveness probe, will be restarted", 1)
		a.LastTimestamp, b.LastTimestamp = ago(5*time.Minute), ago(5*time.Minute)
		one, o := int32(1), w.objects()
		d := o[0].(*appsv1.Deployment)
		d.Spec.Replicas, d.Status.Replicas, d.Status.ReadyReplicas, d.Status.AvailableReplicas = &one, 1, 1, 1
		objs = append(append(objs, o...), a, b)
	}
	c := answerLogs(fake.NewSimpleClientset(objs...))
	r, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Items) != 0 || len(r.Restarted) != 3 || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "look at node node-a first: deployment/prod/api, deployment/prod/pay, deployment/prod/web") {
		t.Errorf("%+v\n%+v\n%q", r.Items, r.Restarted, r.Notes)
	}
	for _, it := range r.Restarted {
		if it.Who != nil {
			t.Errorf("%s: who = %+v", it.Target, it.Who)
		}
	}
}

// contextNamed is a kubeconfig for the workload whose second context has this name.
func contextNamed(t *testing.T, name string, w workload) string {
	t.Helper()
	isolateAlertEnv(t)
	srv := httptest.NewServer(apiHandler(w))
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "kubeconfig")
	writeFile(t, path, fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"other","clusters":[{"name":"c","cluster":{"server":%q}}],"contexts":[{"name":"other","context":{"cluster":"c"}},{"name":%s,"context":{"cluster":"c","namespace":"prod"}}]}`, srv.URL, mustJSON(t, name)))
	t.Setenv("KUBECONFIG", path)
	return path
}

// The context gets into the commands after the text of the cluster was cleaned.
func TestCommandsNameTheContextAndStayClean(t *testing.T) {
	const name = "stage\x1b[2J"
	bad := brokenImage("a")
	bad.status.ContainerStatuses[0].State.Waiting.Message = "Back-off \x1b[1;32mpulling\u202e image"
	for what, w := range map[string]workload{"broken": bad, "restarted": restartedTimes(1, "Error", 1, 4*time.Minute, true)} {
		contextNamed(t, name, w)
		for _, args := range [][]string{{"scan", "-n", "prod"}, {"investigate", "deployment/" + w.name}, {"investigate", "deployment/" + w.name, "--details"}} {
			out, errOut, _ := run(t, append(args, "--context", name)...)
			if strings.ContainsAny(out+errOut, "\x1b\u202e") {
				t.Errorf("%s, %v: %q", what, args, out+errOut)
			}
			if (args[0] == "scan" || what == "broken") && !strings.Contains(out, "--context 'stage[2J'") {
				t.Errorf("%s, %v: no context in\n%s%s", what, args, out, errOut)
			}
		}
	}
}

// A credential in a message, and one in the name of the context, stay out of what
// leaves the machine.
func TestCredentialsStayHere(t *testing.T) {
	const token = "ghp_SuperSecretToken1234"
	w := brokenImage("a")
	w.status.ContainerStatuses[0].State.Waiting.Message = `failed to pull: Get "https://deploy:` + token + `@registry.example.com/v2/": unauthorized`
	path := contextNamed(t, "https://deploy:"+token+"@k8s.example.com", w)
	target := model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "a"}
	res, err := runInvestigationPipeline(context.Background(), target, 30*time.Minute, investigateOptions{kubeconfig: path, context: "https://deploy:" + token + "@k8s.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var md strings.Builder
	if err := report.Markdown(&md, res); err != nil {
		t.Fatal(err)
	}
	sent := map[string]string{"markdown": md.String(), "slack": report.Plain(res), "facts": mustJSON(t, res.Observations)}
	choice, err := chooseCluster(path, "https://deploy:"+token+"@k8s.example.com")
	if err != nil {
		t.Fatal(err)
	}
	m := server.MCPServer{Store: record.NewStore(t.TempDir()), Inv: choice.investigator(fixed{res})}
	for _, detail := range []string{"", "full"} {
		out, err := m.HandleMessage([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"investigate","arguments":{"target":"deployment/a","namespace":"prod","detail":"` + detail + `"}}}`))
		if err != nil {
			t.Fatal(err)
		}
		sent["mcp "+detail] = string(out)
	}
	for where, text := range sent {
		if strings.Contains(text, token) || len(text) < 100 {
			t.Errorf("%s: %s", where, text)
		}
	}
}

type fixed struct{ res *api.InvestigationResult }

func (f fixed) Investigate(context.Context, *api.InvestigationRequest) (*api.InvestigationResult, error) {
	return f.res, nil
}

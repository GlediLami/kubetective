package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/alertgroup"
	"github.com/GlediLami/kubetective/internal/changes"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/internal/upgrade"
)

// The container of one workload is fine again and its service is still down. That
// one is broken, so it counts in the group about the service.
func TestRestartedWorkloadInAServiceGroup(t *testing.T) {
	needs := corev1.EnvVar{Name: "QUEUE_HOST", Value: "queue"}
	w := restartedTimes(1, "Error", 1, 4*time.Minute, true)
	w.spec.Containers[0].Env = []corev1.EnvVar{needs}
	c := onceCluster(w)
	objs := append(notReady("orders", nil, needs).objects(),
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "queue", Namespace: "prod"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "queue"}}},
		&corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "queue", Namespace: "prod"}})
	for _, o := range objs {
		if err := c.Tracker().Add(o); err != nil {
			t.Fatal(err)
		}
	}
	c.PrependReactor("get", "pods/log", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &runtime.Unknown{Raw: []byte("error: queue connection lost")}, nil
	})
	r, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	r.Text(&b)
	if len(r.Items) != 2 || len(r.Restarted) != 0 || len(r.Groups) != 1 || !strings.Contains(b.String(), "2 of 2 broken workloads fail because service/prod/queue is down") {
		t.Errorf("%s", b.String())
	}
}

// Text of the cluster gets into the groups of a scan, the answer for many alerts,
// the list of changes and the upgrade check. A credential stays out of all of them,
// and so does what a terminal acts on.
func TestNewOutputsAreClean(t *testing.T) {
	const token = "ghp_SuperSecretToken1234"
	const url = "https://deploy:" + token + "@registry.example.com/v2/"
	var ws []workload
	for _, n := range []string{"a", "b"} {
		w := brokenImage(n)
		w.status.ContainerStatuses[0].State.Waiting.Message = "\x1b[2Jfailed to pull: Get \"" + url + "\": dial tcp: i/o timeout"
		w.status.ContainerStatuses[0].Image = w.spec.Containers[0].Image
		ws = append(ws, w)
	}
	event := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "h", Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: "HorizontalPodAutoscaler", Namespace: "prod", Name: "a"},
		Reason: "SuccessfulRescale", Message: "New size: 3\x1b[2J; reason: " + url, LastTimestamp: ago(5 * time.Minute)}
	objs := []runtime.Object{goodNode("node-a", nil), goodNode("node-b", nil), event,
		&autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "prod"}, Spec: autoscalingv2.HorizontalPodAutoscalerSpec{ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{Kind: "Deployment", Name: "a"}, MaxReplicas: 5}}}
	c := cluster(objs, ws...)
	sent := map[string]string{}

	r, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Groups) != 1 {
		t.Fatalf("groups: %+v %+v", r.Groups, r.Items)
	}
	var b strings.Builder
	r.Text(&b)
	sent["scan"], sent["scan json"] = b.String(), mustJSON(t, r)

	ans := answerFor(t, c, podAlert("a"), podAlert("b"))
	sent["alerts"], sent["alerts json"] = report.Group(ans.Group, ans.Results[0].Meta, nil), mustJSON(t, ans.Group)
	var text bytes.Buffer
	if err := renderGroup(visible{&text}, "text", true, clusterChoice{}, ans); err != nil {
		t.Fatal(err)
	}
	sent["alert command"] = text.String()

	list, err := changes.List(context.Background(), c, changes.Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	b.Reset()
	list.Text(visible{&b})
	sent["changes"], sent["changes json"] = b.String(), mustJSON(t, list)
	if !strings.Contains(b.String(), "New size: 3") {
		t.Errorf("changes miss the event:\n%s", b.String())
	}

	up, err := upgrade.Run(context.Background(), c, upgrade.Options{})
	if err != nil {
		t.Fatal(err)
	}
	b.Reset()
	if err := renderUpgrade(visible{&b}, "text", clusterChoice{}, up); err != nil {
		t.Fatal(err)
	}
	sent["upgrade"], sent["upgrade json"] = b.String(), mustJSON(t, up)
	for where, s := range sent {
		if strings.Contains(s, token) || strings.Contains(s, "\x1b") || len(s) < 50 {
			t.Errorf("%s: %q", where, s)
		}
	}
}

// An API server that answers some lists and hangs on the others. The upgrade check
// names what is missing, and asks for nothing twice.
func TestUpgradeCheckWithAServerThatHangs(t *testing.T) {
	end := make(chan struct{})
	var hanging atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/nodes":
			fmt.Fprint(w, `{"kind":"NodeList","apiVersion":"v1","items":[{"metadata":{"name":"node-a"}},{"metadata":{"name":"node-b"}}]}`)
		case "/api/v1/pods":
			fmt.Fprint(w, `{"kind":"PodList","apiVersion":"v1","items":[]}`)
		default:
			hanging.Add(1)
			select {
			case <-r.Context().Done():
			case <-end:
			}
		}
	}))
	defer srv.Close()
	defer close(end)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL, Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	res, err := upgrade.Run(context.Background(), client, upgrade.Options{To: "1.35"})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	res.Text(&b)
	for _, want := range []string{"poddisruptionbudgets (it could not be read)", "persistentvolumes (it could not be read)", "admission webhooks (it could not be read)"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("no %q in\n%s", want, b.String())
		}
	}
	if n := hanging.Load(); n > 8 {
		t.Errorf("%d reads that hang", n)
	}
}

func answerFor(t *testing.T, c *fake.Clientset, alerts ...string) *alertgroup.Answer {
	t.Helper()
	p, err := alert.Parse(alert.Alertmanager, []byte(`{"alerts":[`+strings.Join(alerts, ",")+`]}`))
	if err != nil {
		t.Fatal(err)
	}
	ans, err := alertgroup.Run(context.Background(), p, alertgroup.Options{Investigate: answers(c)})
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

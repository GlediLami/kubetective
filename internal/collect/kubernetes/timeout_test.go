package kubernetes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// A list that the API server needs a minute for has to come through.
func TestClientGivesUpAfterTheServer(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(file, []byte(`{"current-context":"a","contexts":[{"name":"a","context":{"cluster":"x"}}],"clusters":[{"name":"x","cluster":{"server":"http://127.0.0.1:1"}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, cfg, err := Client(file, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Timeout <= 60*time.Second || cfg.Timeout > 2*time.Minute {
		t.Errorf("timeout %s", cfg.Timeout)
	}
}

// The node of the pod is gone. Its containers are not asked one after the other,
// and the report says that the logs are missing.
func TestLogsOfANodeThatDoesNotAnswer(t *testing.T) {
	before := logTimeout
	logTimeout = 50 * time.Millisecond
	defer func() { logTimeout = before }()
	var calls atomic.Int32
	end := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-r.Context().Done():
		case <-end:
		}
	}))
	defer srv.Close()
	defer close(end)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "api"}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "a"}, {Name: "b"}, {Name: "c"}}}}
	c := New(client).newRun(time.Now())
	if obs := c.logSnippets(context.Background(), &collect.ScopePlan{Logs: true}, pod, model.ResourceRef{}, model.SourceRef{}); len(obs) > 0 {
		t.Errorf("got %+v", obs)
	}
	if calls.Load() != 1 {
		t.Errorf("%d reads", calls.Load())
	}
	gaps := c.blind.Observations("k8s", model.ResourceRef{})
	if len(gaps) != 1 || !strings.Contains(gaps[0].Payload["resource"].(string), "pods/log") {
		t.Errorf("got %+v", gaps)
	}
}

// The lists of the other namespaces only add to the answer about a node. When the
// API server hangs on them, they stop together and not one after the other.
func TestNodeWhenOtherListsHang(t *testing.T) {
	before := compareTimeout
	compareTimeout = 100 * time.Millisecond
	defer func() { compareTimeout = before }()
	end := make(chan struct{})
	pods := `{"kind":"PodList","apiVersion":"v1","items":[`
	for i := range 5 {
		if i > 0 {
			pods += ","
		}
		pods += fmt.Sprintf(`{"metadata":{"name":"p","namespace":"team-%d","creationTimestamp":"2026-01-01T00:00:00Z"},"spec":{"nodeName":"node-a","containers":[{"name":"c"}]},"status":{"phase":"Running","containerStatuses":[{"name":"c","state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}`, i)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/nodes/node-a":
			fmt.Fprint(w, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node-a"}}`)
		case r.URL.Path == "/api/v1/pods":
			fmt.Fprint(w, pods+"]}")
		case strings.HasPrefix(r.URL.Path, "/api/v1/namespaces/team-"):
			select {
			case <-r.Context().Done():
			case <-end:
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
		}
	}))
	defer srv.Close()
	defer close(end)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	c, start := New(client).newRun(time.Now()), time.Now()
	obs, _, err := c.collectNode(context.Background(), &collect.ScopePlan{}, "node-a")
	if err != nil || time.Since(start) > 5*time.Second {
		t.Fatalf("%v after %s", err, time.Since(start))
	}
	named := false
	for _, o := range obs {
		if o.Kind == "node.pods" {
			named = len(o.Payload["failing"].([]map[string]any)) == 5
		}
	}
	gaps := c.blind.Observations("k8s", model.ResourceRef{})
	if !named || len(gaps) == 0 {
		t.Errorf("failing pods named: %v, gaps %+v", named, gaps)
	}
}

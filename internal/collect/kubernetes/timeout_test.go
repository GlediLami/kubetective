package kubernetes

import (
	"context"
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

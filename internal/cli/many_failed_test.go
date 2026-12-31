package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// failedPods are evicted because of their own disk limit, one each minute. The first is the newest.
func failedPods(w workload, n int) (out []runtime.Object) {
	for i := range n {
		for _, o := range w.objects() {
			if p, ok := o.(*corev1.Pod); ok {
				p.Name, p.UID, p.CreationTimestamp = fmt.Sprintf("%s-old%03d", w.name, i), "", ago(time.Duration(i+2)*time.Minute)
				p.Spec.NodeName = "node-a"
				p.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "Pod ephemeral local storage usage exceeds the total limit of containers 10Mi. "}
				out = append(out, p)
			}
		}
	}
	return out
}

func requests(c *fake.Clientset) map[string]int {
	n := map[string]int{}
	for _, a := range c.Actions() {
		what := a.GetVerb() + " " + a.GetResource().Resource
		if s := a.GetSubresource(); s != "" {
			what += "/" + s
		}
		n[what]++
		n[""]++
	}
	return n
}

func withLogs(t *testing.T, c *fake.Clientset, name string) *api.InvestigationResult {
	t.Helper()
	req := &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: name}, Window: api.Since(30 * time.Minute), Scope: api.ScopeOptions{Logs: true}}
	res, err := newEngine(k8scollect.New(c)).Investigate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// The client may send 30 requests a second, so their number is the time that it takes.
func TestManyFailedPodsAreFast(t *testing.T) {
	last := 0
	for _, n := range []int{5, 84} {
		w := notReady("api", nil)
		c := nodeCluster(append(failedPods(w, n), goodNode("node-a", nil)), w)
		res := withLogs(t, c, "api")
		got := requests(c)
		if got[""] > 60 || last > 0 && got[""] > last {
			t.Errorf("%d failed pods take %v", n, got)
		}
		t.Logf("%d failed pods: %v", n, got)
		last = got[""]
		wantTop(t, res, model.CatStorage, "more ephemeral storage than its limit")
		gaps := fmt.Sprint(res.EvidenceGaps)
		if want := fmt.Sprintf("only the newest 3 and the oldest of %d failed pods are read in full", n); strings.Contains(gaps, want) != (n > 4) {
			t.Errorf("%d: %s", n, gaps)
		}
		seen := 0
		for _, o := range res.Observations {
			if o.Kind == "pod.state" && o.Payload["phase"] == "Failed" {
				seen++
			}
		}
		if seen != n {
			t.Errorf("%d of %d failed pods are counted", seen, n)
		}
	}
}

// Pods that run and are broken are all read, and so are few failed ones.
func TestBrokenPodsAreAllRead(t *testing.T) {
	w := crashing("api")
	objs := failedPods(w, 3)
	for i := range 6 {
		objs = append(objs, copyOn(fmt.Sprintf("node-%d", i), w))
	}
	c := nodeCluster(objs, w)
	res := withLogs(t, c, "api")
	if n := requests(c)["get pods/log"]; n < 10 {
		t.Errorf("%d logs were read: %v", n, requests(c))
	}
	if slices.ContainsFunc(res.EvidenceGaps, func(g model.EvidenceGap) bool { return strings.Contains(g.Description, "newest") }) {
		t.Errorf("%v", res.EvidenceGaps)
	}
}

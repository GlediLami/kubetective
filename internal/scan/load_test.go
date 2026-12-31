package scan

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// A bad day in a big cluster: a thousand broken workloads and 500 apps that are all
// Degraded. Each app compared with each workload took minutes. The limit is far
// above what it takes now, so a slow machine does not fail it.
func TestManyBrokenWorkloadsAndApps(t *testing.T) {
	var typed []runtime.Object
	for i := range 1000 {
		n := fmt.Sprintf("w%d", i)
		typed = append(typed, pod(n+"-1", of(n), crashing))
	}
	var apps []string
	for i := range 500 {
		more := ""
		for j := range 20 {
			more += fmt.Sprintf(", {version: v1, kind: ConfigMap, namespace: prod, name: c%d-%d, status: Synced}", i, j)
		}
		apps = append(apps, strings.Replace(application(fmt.Sprintf("w%d", i), "Degraded"), "status: Synced}]", "status: Synced}"+more+"]", 1))
	}
	w := newWorld(t, typed, apps...)
	start := time.Now()
	r := w.scan(t, &verdicts{}, Options{})
	took := time.Since(start)
	t.Logf("%s", took)
	if took > 5*time.Second {
		t.Errorf("took %s", took)
	}
	if len(r.Items) != 20 || r.Skipped != 980 {
		t.Errorf("%d items, %d skipped", len(r.Items), r.Skipped)
	}
	for _, it := range r.Items {
		var n int
		if _, _ = fmt.Sscanf(it.Target.Name, "w%d", &n); (len(it.AlsoFailing) == 1) != (n < 500) {
			t.Errorf("%s: %v", it.Target, it.AlsoFailing)
		}
	}
}

// 5000 pods on 500 nodes, and a node pool of 50 nodes where everything fails.
func TestGroupsOfABigCluster(t *testing.T) {
	var objs []runtime.Object
	for i := range 500 {
		pool := "good"
		if i < 50 {
			pool = "bad"
		}
		at := fmt.Sprintf("node-%d", i)
		objs = append(objs, node(at, fmt.Sprintf("eu-%d", i%3), pool, true))
		for j := range 10 {
			n := fmt.Sprintf("w-%d-%d", i, j)
			opts := []func(*corev1.Pod){of(n), on(at)}
			if pool == "bad" {
				opts = append(opts, crashing)
			}
			objs = append(objs, pod(n, opts...))
		}
	}
	w := newWorld(t, objs)
	start := time.Now()
	r := w.scan(t, &verdicts{}, Options{})
	took := time.Since(start)
	t.Logf("%s", took)
	if took > 20*time.Second {
		t.Errorf("took %s", took)
	}
	if len(r.Groups) != 1 || r.Groups[0].ID != "node-pool/bad" || r.Groups[0].Counts.Broken != 500 {
		t.Errorf("groups %s", groupsOf(r))
	}
}

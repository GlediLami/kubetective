package changes

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

// A cluster with 500 nodes and 1000 Deployments that keep ten versions each, which is
// about 5000 pods, just after a rollout of everything. The limit is far above what it
// takes now, so a slow machine does not fail it.
func TestChangesOfABigCluster(t *testing.T) {
	var objs []kruntime.Object
	for i := range 500 {
		objs = append(objs, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("node-%d", i), CreationTimestamp: ago(48 * time.Hour)}})
	}
	for i := range 1000 {
		name := fmt.Sprintf("w%d", i)
		objs = append(objs, deployment(name, 480*time.Hour, edit("helm", "", time.Hour)))
		for n := 1; n <= 10; n++ {
			age := time.Hour + time.Duration(10-n)*24*time.Hour
			objs = append(objs, replicaSet(name, fmt.Sprintf("%s-%d", name, n), n, age, template(fmt.Sprintf("web:%d", n))))
		}
		for j := range 8 {
			e := event("Deployment", name, "ScalingReplicaSet", fmt.Sprintf("Scaled up replica set %s-10 from %d to %d", name, j, j+1), time.Hour-time.Duration(j)*time.Minute)
			e.Name = fmt.Sprintf("%s-%d", name, j)
			objs = append(objs, e)
		}
	}
	c := fake.NewSimpleClientset(objs...)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	r := list(t, c, Options{})
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	t.Logf("%s, %d MB allocated in all, %d changes", took, (after.TotalAlloc-before.TotalAlloc)>>20, r.Total)
	if took > 20*time.Second {
		t.Errorf("took %s", took)
	}
	if r.Total != 1000 {
		t.Errorf("%d changes, want one rollout of each Deployment", r.Total)
	}
}

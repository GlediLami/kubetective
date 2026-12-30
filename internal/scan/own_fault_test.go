package scan

import (
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Zones and pools with nodes that are down follow the same rule as one node, also for
// workloads that nobody investigated.
func TestFailedBeforeTheZone(t *testing.T) {
	broken := func(d time.Duration) func(*corev1.Pod) { return notReadySince(d) }
	for name, c := range map[string]struct {
		d    time.Duration
		want string
	}{
		"long before the nodes": {3 * time.Hour, "zone/eu-c comparison 6/9 0/24 bad-0,bad-1,bad-2,bad-3,bad-4,bad-5"},
		"with the nodes":        {58 * time.Minute, "zone/eu-c comparison 9/9 0/24 bad-0,bad-1,bad-2,bad-3,bad-4,bad-5,old-0,old-1,old-2"},
	} {
		objs := fleet()[:0]
		for i := range 9 {
			n, zone := fmt.Sprintf("node-%d", i), string("abc"[i/3])
			objs = append(objs, node(n, "eu-"+zone, "all", i < 6))
			for j := range 4 {
				if i < 6 {
					objs = append(objs, pod(fmt.Sprintf("ok-%d-%d", i, j), of(fmt.Sprintf("ok-%d-%d", i, j)), on(n)))
				}
			}
		}
		for i := range 6 {
			n := fmt.Sprintf("bad-%d", i)
			objs = append(objs, pod(n, of(n), on(fmt.Sprintf("node-%d", 6+i%3)), broken(58*time.Minute)))
		}
		for i := range 3 {
			n := fmt.Sprintf("old-%d", i)
			objs = append(objs, pod(n, of(n), on(fmt.Sprintf("node-%d", 6+i)), broken(c.d)))
		}
		res := newWorld(t, objs).scan(t, &verdicts{}, Options{Max: 50})
		if got := groupsOf(res); got != c.want {
			t.Errorf("%s: %s\n%s", name, got, textOf(res))
		}
	}
}

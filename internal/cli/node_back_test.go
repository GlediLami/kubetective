package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

// The pods of a node that was down need some minutes after it is back, however old they are.
func TestNodeThatJustCameBack(t *testing.T) {
	for d, early := range map[time.Duration]bool{5 * time.Second: true, 4 * time.Minute: true, 6 * time.Minute: false, 24 * time.Hour: false} {
		t.Run(d.String(), func(t *testing.T) {
			node := goodNode("node-a", func(n *corev1.Node) {
				for i := range n.Status.Conditions {
					n.Status.Conditions[i].LastTransitionTime = ago(d)
				}
			})
			objs := []runtime.Object{node, goodNode("node-b", nil)}
			var ws []workload
			for _, name := range []string{"api", "web"} {
				w := healthy(name)
				objs = append(objs, copyOn("node-b", w))
				w.age, w.status = time.Hour, corev1.PodStatus{Phase: corev1.PodPending}
				ws = append(ws, w)
			}
			res := diagnoseNodeOn(t, "node-a", nodeCluster(objs, ws...))
			gaps := fmt.Sprint(res.EvidenceGaps)
			if !early {
				wantTop(t, res, model.CatNodeUnusable, "Pods of 2 workloads fail only on node node-a")
				if strings.Contains(gaps, "too early") {
					t.Error(gaps)
				}
				return
			}
			if len(res.Hypotheses) != 0 || !strings.Contains(gaps, "The node became ready") || !strings.Contains(gaps, "prod/api-") || !strings.Contains(gaps, "prod/web-") {
				t.Errorf("%+v %s", res.Hypotheses, gaps)
			}
		})
	}
}

package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// The runtime hung and the pods went unready. 20 minutes later the kubelet died too, and
// the condition of the node has the time of that. Being earlier alone proves nothing.
func TestNodeThatWentDownTwice(t *testing.T) {
	missing := func(name string) workload {
		w := brokenImage(name)
		w.status.ContainerStatuses[0].State.Waiting.Message = `Back-off pulling image "x:1": ErrImagePull: rpc error: x:1: not found`
		return w
	}
	noRegistry := func(name string) workload {
		w := brokenImage(name)
		w.status.ContainerStatuses[0].State.Waiting.Message = `Back-off pulling image "x:1": ErrImagePull: dial tcp: i/o timeout`
		return w
	}
	ended := func(code int32, reason string) workload {
		w := loops("own", 8, 30*time.Minute)
		s := &w.status.ContainerStatuses[0]
		s.LastTerminationState.Terminated.ExitCode, s.LastTerminationState.Terminated.Reason = code, reason
		return w
	}
	late := failsSince(loops("own", 2, 5*time.Minute), "node-a", 30*time.Minute)
	for name, c := range map[string]struct {
		w   workload
		own bool
	}{
		"only not ready":                  {failsSince(notReady("own", nil), "node-a", 30*time.Minute), false},
		"a crash loop":                    {failsSince(ended(1, "Error"), "node-a", 30*time.Minute), true},
		"killed from outside":             {failsSince(ended(137, "Error"), "node-a", 30*time.Minute), false},
		"not ready, and crashed later":    {late, false},
		"an image that does not exist":    {failsSince(missing("own"), "node-a", 30*time.Minute), true},
		"a registry that gives no answer": {failsSince(noRegistry("own"), "node-a", 30*time.Minute), false},
	} {
		t.Run(name, func(t *testing.T) {
			objs, ws := downNode()
			for i := range ws {
				ws[i] = failsSince(ws[i], "node-a", 30*time.Minute)
			}
			k := cluster(objs, append(ws, c.w)...)
			for _, target := range []string{"api", "own"} {
				res := diagnose(t, k, "deployment", target)
				said := false
				for _, h := range res.Hypotheses {
					for _, l := range h.Score.Lines {
						said = said || strings.Contains(l.Label, "so the node is not the reason")
					}
				}
				if own := c.own && target == "own"; said != own || !own && topHypothesis(res).Category != model.CatNodeDown && target == "api" {
					t.Errorf("%s: said %v, top %+v", target, said, topHypothesis(res))
				}
			}
			r, text := scanOf(t, k, nil)
			if len(r.Groups) != 1 || r.Items[0].Severity != model.SevCritical || !strings.HasPrefix(r.Groups[0].ID, "node/node-a") {
				t.Errorf("%s", text)
			}
		})
	}
}

package scan

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// Ready changes when a node dies. That is no start, and nothing is worth waiting for.
func TestNodeThatDiedAMomentAgo(t *testing.T) {
	ran := func(p *corev1.Pod) { at := ago(17 * time.Minute); p.Status.StartTime = &at }
	for name, c := range map[string]struct {
		ready  bool
		refuse bool
		joined time.Duration // the age of the node
		early  string
	}{
		"the node is down":     {ready: false},
		"the node is fine":     {ready: true, early: "stopped being ready less than a minute ago, too early to say"},
		"the node just joined": {joined: 40 * time.Second, early: "stopped being ready less than a minute ago, too early to say"},
		"nobody knows that":    {refuse: true, early: "stopped being ready less than a minute ago, too early to say"},
	} {
		t.Run(name, func(t *testing.T) {
			objs := []runtime.Object{}
			for _, o := range fleet() {
				if n, ok := o.(*corev1.Node); ok && n.Name == "node-7" {
					n = node("node-7", "eu-c", "small", c.ready)
					if c.joined > 0 {
						n.CreationTimestamp = ago(c.joined)
					}
					o = n
				}
				if p, ok := o.(*corev1.Pod); !ok || p.Spec.NodeName != "node-7" {
					objs = append(objs, o)
				}
			}
			for i := range 4 {
				n := fmt.Sprintf("bad-%d", i)
				objs = append(objs, pod(n, of(n), on("node-7"), notReadySince(10*time.Second), ran))
			}
			k := fake.NewClientset(objs...)
			if c.refuse {
				k.PrependReactor("*", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("no"))
				})
			}
			r := scanClient(t, k)
			if c.early == "" {
				if len(r.TooEarly) != 0 || len(r.Items) != 4 || !strings.HasPrefix(groupsOf(r), "node/node-7 ") {
					t.Errorf("%s\n%s", groupsOf(r), textOf(r))
				}
				return
			}
			if len(r.Items) != 0 || len(r.TooEarly) != 4 || !strings.HasPrefix(r.TooEarly[0].Cause, c.early) {
				t.Errorf("%s", textOf(r))
			}
			if c.refuse && !strings.Contains(textOf(r), "could not be read: nodes") {
				t.Errorf("%s", textOf(r))
			}
		})
	}
}

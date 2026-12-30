package diag

import (
	"context"
	"errors"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// account answers access reviews. It fails the test for a question about Secrets.
func account(t *testing.T, may func(*authv1.ResourceAttributes) bool) *fake.Clientset {
	c := fake.NewClientset()
	c.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		r := a.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview).DeepCopy()
		if r.Spec.ResourceAttributes.Resource == "secrets" {
			t.Error("asked for Secrets")
		}
		r.Status.Allowed = may(r.Spec.ResourceAttributes)
		return true, r, nil
	})
	return c
}

func TestAccess(t *testing.T) {
	inTeam := func(a *authv1.ResourceAttributes) bool { return a.Namespace == "team-a" }
	for _, tc := range []struct {
		name  string
		may   func(*authv1.ResourceAttributes) bool
		level Level
		want  []string
		not   string
	}{
		{"everything", func(*authv1.ResourceAttributes) bool { return true }, OK, []string{"all namespaces: 30 of 30 reads allowed"}, "unreadable"},
		{"one namespace", inTeam, WARN, []string{"team-a: 19 of 30 reads allowed", "nodes unreadable: node causes will be missing", "a scan covers team-a only"}, "events unreadable"},
		{"no logs", func(a *authv1.ResourceAttributes) bool { return inTeam(a) && a.Subresource != "log" }, WARN, []string{"team-a: 18 of 30", "pods/log unreadable"}, "pods unreadable"},
		{"all but nodes", func(a *authv1.ResourceAttributes) bool { return a.Resource != "nodes" }, WARN, []string{"all namespaces: 29 of 30", "nodes unreadable"}, "team-a"},
		{"another namespace", func(a *authv1.ResourceAttributes) bool { return a.Namespace == "team-b" }, FAIL, []string{"in all namespaces or in team-a", "kubetective doctor -n"}, "reads allowed"},
		// Half a right is not enough: finding a pod needs the list.
		{"get without list", func(a *authv1.ResourceAttributes) bool { return inTeam(a) && a.Verb == "get" }, FAIL, []string{"pods cannot be read"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			level, got := Access(context.Background(), account(t, tc.may), "team-a")
			if level != tc.level || tc.not != "" && strings.Contains(got, tc.not) {
				t.Errorf("%s: %s", level, got)
			}
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q is missing in: %s", w, got)
				}
			}
		})
	}
	c := fake.NewClientset()
	c.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("down") })
	if level, got := Access(context.Background(), c, "team-a"); level != WARN || !strings.Contains(got, "could not be checked: down") {
		t.Errorf("%s: %s", level, got)
	}
}

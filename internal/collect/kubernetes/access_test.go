package kubernetes

import (
	"os"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// deploy/rbac.yaml and Reads must name the same kinds.
func TestReadsMatchTheClusterRole(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	granted := map[string][]string{} // group/resource to verbs
	for _, doc := range strings.Split(string(b), "\n---\n") {
		var role rbacv1.ClusterRole
		if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
			t.Fatal(err)
		}
		if role.Kind != "ClusterRole" {
			continue
		}
		for _, r := range role.Rules {
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					granted[g+" "+res] = append(granted[g+" "+res], r.Verbs...)
				}
			}
		}
	}
	if len(granted) == 0 {
		t.Fatal("no ClusterRole found")
	}
	needed := map[string]bool{}
	for _, r := range Reads {
		k := r.Group + " " + r.Resource
		needed[k] = true
		for _, v := range r.Verbs {
			if !slices.Contains(granted[k], v) {
				t.Errorf("the collectors %s %s, and deploy/rbac.yaml does not allow it", v, k)
			}
		}
		if r.Lost == "" {
			t.Errorf("%s does not say what is lost without it", k)
		}
	}
	for k, verbs := range granted {
		if !needed[k] {
			t.Errorf("deploy/rbac.yaml allows %s, and Reads does not name it", k)
		}
		for _, v := range verbs {
			if v != "get" && v != "list" && v != "watch" {
				t.Errorf("%s: %s is not a read", k, v)
			}
		}
		if strings.Contains(k, "secrets") {
			t.Error("Secrets are never read")
		}
	}
}

func TestDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{{"web", "web", 0}, {"wbe", "web", 1}, {"chekout", "checkout", 1}, {"web", "", 3}, {"", "db", 2}, {"api", "web", 3}} {
		if got := distance(tc.a, tc.b); got != tc.want {
			t.Errorf("distance(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

package kubernetes

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// rules returns the verbs by group and resource of every role in a file, and fails
// for a kind of object that the file should not have.
func rules(t *testing.T, file string, kinds ...string) map[string][]string {
	t.Helper()
	b, err := os.ReadFile("../../../deploy/" + file)
	if err != nil {
		t.Fatal(err)
	}
	granted := map[string][]string{}
	var found []string
	for _, doc := range strings.Split(string(b), "\n---\n") {
		var role rbacv1.ClusterRole // a Role has the same fields
		if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
			t.Fatal(err)
		}
		found = append(found, role.Kind)
		for _, r := range role.Rules {
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					granted[g+" "+res] = append(granted[g+" "+res], r.Verbs...)
				}
			}
		}
	}
	slices.Sort(found)
	if !slices.Equal(found, kinds) {
		t.Errorf("%s holds %v, want %v", file, found, kinds)
	}
	return granted
}

// The roles in deploy/ and Reads must name the same kinds.
func TestReadsMatchTheRoles(t *testing.T) {
	for _, r := range Reads {
		if r.Lost == "" {
			t.Errorf("%s does not say what is lost without it", r.Resource)
		}
	}
	for file, tc := range map[string]struct {
		granted map[string][]string
		one     bool // for one namespace
	}{
		"rbac.yaml":           {rules(t, "rbac.yaml", "ClusterRole", "ClusterRoleBinding", "ServiceAccount"), false},
		"rbac-namespace.yaml": {rules(t, "rbac-namespace.yaml", "Role", "RoleBinding", "ServiceAccount"), true},
	} {
		needed := map[string]bool{}
		for _, r := range Reads {
			if tc.one && r.Cluster {
				continue // a Role cannot give it
			}
			k := r.Group + " " + r.Resource
			needed[k] = true
			for _, v := range r.Verbs {
				if tc.one && r.Resource == "namespaces" && v == "list" {
					continue
				}
				if !slices.Contains(tc.granted[k], v) {
					t.Errorf("the collectors %s %s, and deploy/%s does not allow it", v, k, file)
				}
			}
		}
		for k, verbs := range tc.granted {
			if !needed[k] {
				t.Errorf("deploy/%s allows %s, and Reads does not name it", file, k)
			}
			for _, v := range verbs {
				if v != "get" && v != "list" && v != "watch" {
					t.Errorf("%s: %s %s is not a read", file, v, k)
				}
			}
			if strings.Contains(k, "secrets") {
				t.Error("Secrets are never read")
			}
		}
	}
}

// The write rights stand in a file of their own, and there are two of them.
func TestActionsRole(t *testing.T) {
	got := rules(t, "rbac-actions.yaml", "Role", "RoleBinding")
	want := map[string][]string{"apps deployments": {"update"}, " pods": {"delete"}}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("rbac-actions.yaml grants %v, want %v", got, want)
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

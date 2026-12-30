package diag

import (
	"context"
	"fmt"
	"strings"

	"k8s.io/client-go/kubernetes"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
)

// Access asks the API server what this account may read: in all namespaces
// first, then in ns. One namespace is enough to work with, so missing access to
// the others is a warning.
func Access(ctx context.Context, client kubernetes.Interface, ns string) (Level, string) {
	all, err := k8scollect.CheckAccess(ctx, client, "")
	if err != nil {
		return WARN, "the permissions could not be checked: " + err.Error()
	}
	if len(all.Denied) == 0 {
		return OK, summary(all)
	}
	if all.Can("pods") || ns == "" {
		return WARN, summary(all)
	}
	one, err := k8scollect.CheckAccess(ctx, client, ns)
	if err != nil {
		return WARN, "the permissions could not be checked: " + err.Error()
	}
	if !one.Can("pods") {
		return FAIL, fmt.Sprintf("pods cannot be read, in all namespaces or in %s, so nothing can be investigated. Try a namespace that you may read: kubetective doctor -n <namespace>. The rights that are needed: deploy/rbac.yaml", ns)
	}
	return WARN, summary(one) + "\nno access to all namespaces: a scan covers " + ns + " only"
}

func summary(a *k8scollect.Access) string {
	where := a.Namespace
	if where == "" {
		where = "all namespaces"
	}
	lines := []string{fmt.Sprintf("%s: %d of %d reads allowed", where, a.Total-len(a.Denied), a.Total)}
	for _, r := range a.Denied {
		lines = append(lines, fmt.Sprintf("%s unreadable: %s will be missing", r.Resource, r.Lost))
	}
	return strings.Join(lines, "\n")
}

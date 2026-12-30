package scan

import (
	"context"
	"slices"
	"strings"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/collect/gitops"
)

// servedKind is a kind that the cluster offers, in its preferred version.
type servedKind struct {
	schema.GroupVersionResource
	kind       string
	namespaced bool
	status     bool // has a status that an operator writes
	list       bool
}

func (k servedKind) name() string { return k.Resource + "." + k.Group }

// served asks which kinds the cluster has. That takes two calls, also with
// hundreds of CRDs, and every account may ask. missed are the groups behind an
// extension API server that gives no answer.
func served(client kubernetes.Interface) (kinds map[schema.GroupResource]servedKind, missed []string, err error) {
	groups, lists, err := client.Discovery().ServerGroupsAndResources()
	if failed, ok := discovery.GroupDiscoveryFailedErrorGroups(err); ok {
		for gv := range failed {
			missed = append(missed, "the API "+gv.String()+", which gives no answer")
		}
		slices.Sort(missed)
	} else if err != nil {
		return nil, nil, err
	}
	preferred := map[string]string{}
	for _, g := range groups {
		preferred[g.Name] = g.PreferredVersion.Version
	}
	kinds = map[schema.GroupResource]servedKind{}
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil {
			continue
		}
		status := map[string]bool{}
		for _, r := range l.APIResources {
			if name, ok := strings.CutSuffix(r.Name, "/status"); ok {
				status[name] = true
			}
		}
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") {
				continue
			}
			gr := schema.GroupResource{Group: gv.Group, Resource: r.Name}
			if _, have := kinds[gr]; have && gv.Version != preferred[gv.Group] {
				continue
			}
			kinds[gr] = servedKind{GroupVersionResource: gr.WithVersion(gv.Version), kind: r.Kind, namespaced: r.Namespaced,
				status: status[r.Name], list: slices.Contains(r.Verbs, "list")}
		}
	}
	return kinds, missed, nil
}

// rights are what this account may list. nil means that the API server cannot
// say, and then trying is the only way.
type rights []authv1.ResourceRule

// listRights asks once for all kinds, so that a scan does not send a request for
// each kind that would be refused.
func listRights(ctx context.Context, client kubernetes.Interface, ns string) rights {
	if ns == "" {
		ns = metav1.NamespaceDefault // the rules of the whole cluster are in every answer
	}
	res, err := client.AuthorizationV1().SelfSubjectRulesReviews().Create(ctx,
		&authv1.SelfSubjectRulesReview{Spec: authv1.SelfSubjectRulesReviewSpec{Namespace: ns}}, metav1.CreateOptions{})
	if err != nil || res.Status.Incomplete || res.Status.EvaluationError != "" {
		return nil
	}
	return res.Status.ResourceRules
}

func (r rights) mayList(k servedKind) bool {
	if len(r) == 0 {
		return true
	}
	has := func(list []string, s string) bool { return slices.Contains(list, "*") || slices.Contains(list, s) }
	return slices.ContainsFunc(r, func(rule authv1.ResourceRule) bool {
		return len(rule.ResourceNames) == 0 && has(rule.Verbs, "list") && has(rule.APIGroups, k.Group) && has(rule.Resources, k.Resource)
	})
}

// Serves asks the cluster in which version it has a kind.
func Serves(client kubernetes.Interface) (gitops.Serves, []string, error) {
	kinds, missed, err := served(client)
	return func(gr schema.GroupResource) (schema.GroupVersionResource, bool) {
		k, ok := kinds[gr]
		return k.GroupVersionResource, ok
	}, missed, err
}

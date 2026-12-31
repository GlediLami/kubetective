package kubernetes

import (
	"context"
	"slices"
	"sync"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
)

// Read is one kind that the collectors read.
type Read struct {
	Group    string
	Resource string // "pods/log" for a subresource
	Verbs    []string
	// Lost is what nobody finds out without it. It completes "... will be missing".
	Lost string
	// Cluster is set for a read that has no namespace, or that covers all of them.
	Cluster bool
	// Optional is set for a kind that many clusters do not have.
	Optional bool
	// Qualified is set when the resource alone does not say whose it is.
	Qualified bool
}

// Name is what reports call the kind.
func (r Read) Name() string {
	if r.Qualified {
		return r.Resource + "." + r.Group
	}
	return r.Resource
}

// lostNode is one text, so that a list of missing rights has one line for them.
const lostNode = "volumes that hang at a node, and its last sign of life"

// Reads is everything the collectors read. deploy/rbac.yaml grants the same, and
// deploy/rbac-namespace.yaml what one namespace can have. A test compares them. Secrets are never read.
var Reads = []Read{
	{Resource: "pods", Verbs: []string{"get", "list"}, Lost: "broken pods"},
	{Resource: "pods/log", Verbs: []string{"get"}, Lost: "causes that only a log names"},
	{Resource: "events", Verbs: []string{"list"}, Lost: "reasons that only an event names (scheduling, images, volumes)"},
	{Resource: "nodes", Verbs: []string{"get", "list"}, Lost: "node causes", Cluster: true},
	{Resource: "namespaces", Verbs: []string{"get", "list"}, Lost: "namespaces that do not finish deleting"},
	{Resource: "persistentvolumeclaims", Verbs: []string{"get", "list"}, Lost: "volume claims that are not bound, and broken pods with the same storage class"},
	{Resource: "resourcequotas", Verbs: []string{"list"}, Lost: "new and changed quotas in the list of changes"},
	{Resource: "services", Verbs: []string{"get", "list"}, Lost: "service problems and causes in another workload"},
	{Resource: "endpoints", Verbs: []string{"get"}, Lost: "the endpoints of services (the state of their pods is used instead)"},
	{Resource: "limitranges", Verbs: []string{"list"}, Lost: "which LimitRange set a limit that the workload does not have"},
	{Resource: "configmaps", Verbs: []string{"get"}, Lost: "services that only a ConfigMap names"},
	{Group: "apps", Resource: "deployments", Verbs: []string{"get", "list"}, Lost: "rollout problems of Deployments"},
	{Group: "apps", Resource: "replicasets", Verbs: []string{"get", "list"}, Lost: "what the last rollout of a Deployment changed"},
	{Group: "apps", Resource: "statefulsets", Verbs: []string{"get", "list"}, Lost: "rollout problems of StatefulSets"},
	{Group: "apps", Resource: "daemonsets", Verbs: []string{"get", "list"}, Lost: "rollout problems of DaemonSets"},
	{Group: "apps", Resource: "controllerrevisions", Verbs: []string{"list"}, Lost: "what the last rollout of a StatefulSet or DaemonSet changed"},
	{Group: "batch", Resource: "jobs", Verbs: []string{"get", "list"}, Lost: "failed Jobs"},
	{Group: "batch", Resource: "cronjobs", Verbs: []string{"get", "list"}, Lost: "CronJobs"},
	{Group: "autoscaling", Resource: "horizontalpodautoscalers", Verbs: []string{"list"}, Lost: "autoscaling problems"},
	{Group: "policy", Resource: "poddisruptionbudgets", Verbs: []string{"list"}, Lost: "budgets that block the drain of a node"},
	{Group: "coordination.k8s.io", Resource: "leases", Verbs: []string{"get"}, Lost: lostNode, Cluster: true},
	{Group: "storage.k8s.io", Resource: "volumeattachments", Verbs: []string{"list"}, Lost: lostNode, Cluster: true},
	{Group: "storage.k8s.io", Resource: "csinodes", Verbs: []string{"get"}, Lost: lostNode, Cluster: true},
	{Group: "storage.k8s.io", Resource: "storageclasses", Verbs: []string{"get"}, Lost: "whether a full volume claim can grow, and whether a new one waits for the scheduler", Cluster: true},
	{Resource: "persistentvolumes", Verbs: []string{"list"}, Lost: "volumes that keep a pod on one node (only for upgrade-check)", Cluster: true},
	{Group: "networking.k8s.io", Resource: "ingresses", Verbs: []string{"get", "list"}, Lost: "Ingress problems"},
	{Group: "networking.k8s.io", Resource: "ingressclasses", Verbs: []string{"list"}, Lost: "ingress classes that do not exist", Cluster: true},
	{Group: "networking.k8s.io", Resource: "networkpolicies", Verbs: []string{"list"}, Lost: "network policies that block traffic"},
	{Group: "apiregistration.k8s.io", Resource: "apiservices", Verbs: []string{"get"}, Lost: "why an API that blocks a deletion is down", Cluster: true},
	{Group: "apiextensions.k8s.io", Resource: "customresourcedefinitions", Verbs: []string{"list"}, Lost: "custom resources that a pod waits for", Cluster: true},
	{Group: webhookGroup, Resource: "validatingwebhookconfigurations", Verbs: []string{"list"}, Lost: lostWebhooks, Cluster: true},
	{Group: webhookGroup, Resource: "mutatingwebhookconfigurations", Verbs: []string{"list"}, Lost: lostWebhooks, Cluster: true},
	{Group: gatewayGVR.Group, Resource: "gateways", Verbs: []string{"get", "list"}, Lost: "Gateway problems", Optional: true},
	{Group: gatewayGVR.Group, Resource: "httproutes", Verbs: []string{"get", "list"}, Lost: "HTTPRoute problems", Optional: true},
	{Group: certificateGVR.Group, Resource: "certificates", Verbs: []string{"get", "list"}, Lost: "TLS certificates that expired, expire soon or were not issued", Optional: true},
	{Group: certManager, Resource: "certificaterequests", Verbs: []string{"list"}, Lost: "why a TLS certificate is not issued", Optional: true},
	{Group: certManager, Resource: "issuers", Verbs: []string{"get"}, Lost: "Issuers that do not exist or do not work", Optional: true},
	{Group: certManager, Resource: "clusterissuers", Verbs: []string{"get"}, Lost: "ClusterIssuers that do not exist or do not work", Cluster: true, Optional: true},
	{Group: kueueWorkloadGVR.Group, Resource: "workloads", Verbs: []string{"list"}, Lost: "what a Job in a Kueue queue waits for", Optional: true, Qualified: true},
	{Group: scaledObjectGVR.Group, Resource: "scaledobjects", Verbs: []string{"list"}, Lost: "workloads that KEDA scaled to 0 on purpose", Optional: true, Qualified: true},
	{Group: "kustomize.toolkit.fluxcd.io", Resource: "kustomizations", Verbs: []string{"get", "list"}, Lost: "changes by Flux Kustomizations", Optional: true, Qualified: true},
	{Group: "helm.toolkit.fluxcd.io", Resource: "helmreleases", Verbs: []string{"get", "list"}, Lost: "changes by Flux HelmReleases", Optional: true, Qualified: true},
	{Group: "source.toolkit.fluxcd.io", Resource: "gitrepositories", Verbs: []string{"get", "list"}, Lost: "Git sources of Flux that cannot be fetched", Optional: true, Qualified: true},
	{Group: "source.toolkit.fluxcd.io", Resource: "ocirepositories", Verbs: []string{"get", "list"}, Lost: "OCI sources of Flux that cannot be fetched", Optional: true, Qualified: true},
	{Group: "source.toolkit.fluxcd.io", Resource: "helmrepositories", Verbs: []string{"get", "list"}, Lost: "Helm repositories of Flux that cannot be fetched", Optional: true, Qualified: true},
	{Group: "source.toolkit.fluxcd.io", Resource: "helmcharts", Verbs: []string{"get", "list"}, Lost: "charts that Flux cannot fetch", Optional: true, Qualified: true},
	{Group: "source.toolkit.fluxcd.io", Resource: "buckets", Verbs: []string{"get", "list"}, Lost: "buckets of Flux that cannot be fetched", Optional: true, Qualified: true},
	{Group: "argoproj.io", Resource: "applications", Verbs: []string{"get", "list"}, Lost: "changes by Argo CD", Cluster: true, Optional: true, Qualified: true},
}

func nameOf(gvr schema.GroupVersionResource) string {
	for _, r := range Reads {
		if r.Group == gvr.Group && r.Resource == gvr.Resource {
			return r.Name()
		}
	}
	return gvr.Resource
}

func lost(resource string) string {
	for _, r := range Reads {
		if r.Name() == resource {
			return r.Lost
		}
	}
	return "facts about " + resource
}

// Access is what this account may read in one namespace, or in all of them when
// Namespace is empty.
type Access struct {
	Namespace string
	Total     int
	Denied    []Read
}

// Can reports whether a kind may be read.
func (a *Access) Can(resource string) bool {
	return !slices.ContainsFunc(a.Denied, func(r Read) bool { return r.Resource == resource })
}

// CheckAccess asks the API server which of the Reads this account may do. Kinds
// that the cluster does not have are left out.
func CheckAccess(ctx context.Context, client kubernetes.Interface, ns string) (*Access, error) {
	groups := map[string]bool{}
	// Without an answer the optional kinds are left out. They are the ones that
	// most clusters do not have.
	if l, err := client.Discovery().ServerGroups(); err == nil {
		for _, g := range l.Groups {
			groups[g.Name] = true
		}
	}
	var reads []Read
	for _, r := range Reads {
		if !r.Optional || groups[r.Group] {
			reads = append(reads, r)
		}
	}
	denied, errs := make([]bool, len(reads)), make([]error, len(reads))
	var wg sync.WaitGroup
	slots := make(chan struct{}, customParallel)
	for i, r := range reads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			allowed, err := mayRead(ctx, client, r, ns)
			denied[i], errs[i] = !allowed, err
		}()
	}
	wg.Wait()
	out := &Access{Namespace: ns, Total: len(reads)}
	for i, r := range reads {
		if errs[i] != nil {
			return nil, errs[i]
		}
		if denied[i] {
			out.Denied = append(out.Denied, r)
		}
	}
	return out, nil
}

func mayRead(ctx context.Context, client kubernetes.Interface, r Read, ns string) (bool, error) {
	verbs := r.Verbs
	if r.Cluster {
		ns = ""
	} else if r.Resource == "namespaces" && ns != "" {
		verbs = []string{"get"} // a role in one namespace can only show that one
	}
	resource, sub := splitSubresource(r.Resource)
	for _, v := range verbs {
		a := &authv1.ResourceAttributes{Namespace: ns, Verb: v, Group: r.Group, Resource: resource, Subresource: sub}
		if resource == "namespaces" {
			a.Name = ns
		}
		res, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx,
			&authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: a}}, metav1.CreateOptions{})
		if err != nil {
			return false, err
		}
		if !res.Status.Allowed {
			return false, nil
		}
	}
	return true, nil
}

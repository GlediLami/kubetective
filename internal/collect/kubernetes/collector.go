package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// DefaultMaxLogLines caps log tail per container (Stage B, on demand only).
const DefaultMaxLogLines = 50

// logTimeout is for one log. It is a variable for the tests.
var logTimeout = 15 * time.Second

// namespacePodCap bounds namespace-wide investigations (large-cluster guard).
const namespacePodCap = 500

// maxServicePods bounds how many pods behind a service are investigated.
const maxServicePods = 20

// Collector normalizes Kubernetes API state into Observations.
type Collector struct {
	crds      crdCache
	client    kubernetes.Interface
	dyn       dynamic.Interface // optional, for the Gateway API and cert-manager
	ownerKeys []string
	// ownerChosen says that the user set them.
	ownerChosen bool
	certPercent int
}

var _ collect.Collector = (*Collector)(nil)

func New(client kubernetes.Interface) *Collector {
	return &Collector{client: client, ownerKeys: DefaultOwnerKeys}
}

// run is the state of one Collect call. Lists are cached here and not on the
// Collector: the server keeps one Collector for its whole life and serves
// requests in parallel, so a shared cache would go stale and race.
type run struct {
	client   kubernetes.Interface
	dyn      dynamic.Interface
	now      time.Time
	services map[string][]corev1.Service
	sets     map[string][]appsv1.ReplicaSet
	jobs     map[string][]model.Observation
	// changedAfter has the runs of a CronJob whose template differs from the run
	// before, with the time of that one.
	changedAfter map[string]string
	pods         map[string]podList
	events       map[string]eventList
	policies     map[string][]netv1.NetworkPolicy
	nsLabels     map[string]map[string]string
	extra        map[string]customList
	fronted      map[string]bool // services whose routes were reported
	ingresses    map[string][]netv1.Ingress
	// configMaps holds values only while a collection runs. They never get into
	// an observation.
	configMaps map[string]map[string]string

	nodes           *nodeList // nil until listed
	budgets         map[string]budgetList
	cordons         map[string]bool // of single nodes that were read
	owned           map[string]ownedWorkload
	unready         map[string][]customObject
	unreadCRDs      map[string][]string // kinds that this account may not list
	operatorsRead   bool
	deploymentsRead bool
	deployments     []appsv1.Deployment
	deploymentsErr  error
	downDeployments []*appsv1.Deployment
	nodePods        map[string][]corev1.Pod // pods by node
	sizes           map[string][]workloadSize
	revisions       map[string][]appsv1.ControllerRevision
	keda            *bool  // whether the cluster has KEDA, nil until asked
	blind           Unread // reads that failed
	templates       map[string]*corev1.PodTemplateSpec
	limitRanges     map[string][]corev1.LimitRange
	crds            *crdCache // the only cache that outlives a run

	ownerKeys   []string
	ownerChosen bool
	certPercent int
	owners      map[model.ResourceRef]bool // objects whose labels were looked at
	ownerNotes  []model.Observation
}

type podList struct {
	items []corev1.Pod
	next  string // set when there are more
	err   error
}

type budgetList struct {
	items []policyv1.PodDisruptionBudget
	err   error
}

type eventList struct {
	items []corev1.Event
	err   error
}

func (c *Collector) ID() string { return "kubernetes" }

func (c *Collector) Collect(ctx context.Context, scope *collect.ScopePlan) ([]model.Observation, []model.SourceRef, error) {
	return c.newRun(scope.Now).collect(collect.ShareReads(ctx), scope)
}

func (c *Collector) newRun(now time.Time) *run {
	r := &run{
		client:   c.client,
		dyn:      c.dyn,
		now:      now,
		services: map[string][]corev1.Service{},
		sets:     map[string][]appsv1.ReplicaSet{},
		jobs:     map[string][]model.Observation{},

		changedAfter: map[string]string{},
		pods:         map[string]podList{},
		events:       map[string]eventList{},
		policies:     map[string][]netv1.NetworkPolicy{},
		nsLabels:     map[string]map[string]string{},

		extra:     map[string]customList{},
		ingresses: map[string][]netv1.Ingress{},
		fronted:   map[string]bool{},

		configMaps: map[string]map[string]string{},

		budgets: map[string]budgetList{}, cordons: map[string]bool{},
		owned:   map[string]ownedWorkload{},
		unready: map[string][]customObject{}, unreadCRDs: map[string][]string{}, nodePods: map[string][]corev1.Pod{},
		sizes: map[string][]workloadSize{}, revisions: map[string][]appsv1.ControllerRevision{}, crds: &c.crds,
		templates: map[string]*corev1.PodTemplateSpec{}, limitRanges: map[string][]corev1.LimitRange{},
		ownerKeys: c.ownerKeys, ownerChosen: c.ownerChosen, certPercent: c.certPercent, owners: map[model.ResourceRef]bool{},
	}
	if r.now.IsZero() {
		r.now = time.Now()
	}
	return r
}

func (c *run) collect(ctx context.Context, scope *collect.ScopePlan) ([]model.Observation, []model.SourceRef, error) {
	if len(scope.Targets) > 0 && model.IsUpdateKind(scope.Targets[0].Kind) {
		return nil, nil, nil // the collector for Flux and Argo CD reads these
	}
	var obs []model.Observation
	var refs []model.SourceRef

	for _, t := range scope.Targets {
		var o []model.Observation
		var r []model.SourceRef
		var err error
		switch strings.ToLower(t.Kind) {
		case "pod":
			o, r, err = c.collectPod(ctx, scope, t.Namespace, t.Name)
		case "deployment", "deploy":
			o, r, err = c.collectDeployment(ctx, scope, t.Namespace, t.Name)
		case "statefulset", "sts":
			o, r, err = c.collectOwned(ctx, scope, "StatefulSet", t.Namespace, t.Name)
		case "daemonset", "ds":
			o, r, err = c.collectOwned(ctx, scope, "DaemonSet", t.Namespace, t.Name)
		case "service", "svc":
			o, r, err = c.collectService(ctx, scope, t.Namespace, t.Name)
		case "job":
			o, r, err = c.collectJob(ctx, scope, t.Namespace, t.Name)
		case "cronjob", "cj":
			o, r, err = c.collectCronJob(ctx, scope, t.Namespace, t.Name)
		case "ingress", "ing", "httproute", "gateway", "gtw":
			o, r, err = c.collectRoute(ctx, scope, model.CanonicalKind(t.Kind), t.Namespace, t.Name)
		case "certificate", "cert", "certs", "certificates":
			o, r, err = c.collectCertificate(ctx, scope, t.Namespace, t.Name)
		case "node", "no":
			o, r, err = c.collectNode(ctx, scope, t.Name)
		case "namespace", "ns":
			// "namespace/prod" parses to Name=prod with no Namespace; the
			// name is the namespace. Using t.Namespace alone listed pods in
			// "" and found almost nothing.
			ns := t.Namespace
			if ns == "" {
				ns = t.Name
			}
			o, r, err = c.collectNamespace(ctx, scope, ns)
		case "":
			o, r, err = c.collectNamespace(ctx, scope, t.Namespace)
		default:
			err = fmt.Errorf("kubernetes collector: unsupported target kind %q (use pod, deployment, statefulset, daemonset, job, cronjob, service, ingress, httproute, gateway, certificate, node, namespace, kustomization, helmrelease or application)", t.Kind)
		}
		obs = append(obs, o...)
		refs = append(refs, r...)
		switch {
		case apierrors.IsNotFound(err) && !apiMissing(err):
			obs = append(obs, c.missingTarget(ctx, t))
			continue
		case refused(err) || refused(c.pods[t.Namespace].err) && !hasPod(o):
			// What was refused is noted where it was read.
			obs = append(obs, collect.NewObservation("target.unread", model.SourceRef{System: "k8s", Query: "read the target"}, time.Time{}, t, map[string]any{}, 1.0))
		case err != nil:
			return obs, refs, err
		}
		obs = append(obs, c.blastRadius(ctx, t, o)...)
		ns := t.Namespace
		if ns == "" && model.CanonicalKind(t.Kind) == "namespace" {
			ns = t.Name
		}
		c.namespaceOwner(ctx, ns)
	}
	obs = append(obs, c.blamedWebhooks(ctx, obs)...)
	obs = append(obs, c.ownerNotes...)
	// coreDNS availability (DNS-failure evidence): cheap and always fetched
	// when RBAC allows; skipped silently otherwise (like the GitOps CRDs).
	for _, name := range []string{"coredns", "kube-dns"} {
		dep, err := c.client.AppsV1().Deployments("kube-system").Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			c.unreadFor(err, "deployments", "kube-system", "whether the cluster DNS runs", needDNS)
			continue
		}
		res := model.ResourceRef{Kind: "deployment", Namespace: "kube-system", Name: dep.Name}
		ref := model.SourceRef{System: "k8s", Query: "GET deployments/" + name}
		o := deploymentStateObservation(dep, res, ref, c.now)
		// Cluster DNS is context here. A quota problem on it is not a problem of
		// the target.
		o.Payload["context"] = true
		obs = append(obs, collect.NewObservation(o.Kind, ref, o.Timestamp, res, o.Payload, 1.0))
	}
	if logs := scope.Logs || scope.WantsHint("logs"); logs && len(scope.Targets) > 0 {
		c.refusedCallers(ctx, obs, scope.Targets[0])
	}
	obs = append(obs, c.clusterDNS(ctx, obs, scope.Logs || scope.WantsHint("logs"))...)
	if len(scope.Targets) > 0 {
		obs = append(obs, c.blind.Observations("k8s", scope.Targets[0])...)
	}
	// Dedup at the boundary: overlapping scope expansion (e.g. deployment
	// state fetched both directly and via the pod owner chain) emits the same
	// content-hashed observation twice - collapse before handing over.
	return dedupObservations(obs), refs, nil
}

func hasPod(obs []model.Observation) bool {
	return slices.ContainsFunc(obs, func(o model.Observation) bool { return o.Kind == "pod.state" })
}

// dedupObservations keeps the first observation per content-hashed ID.
func dedupObservations(obs []model.Observation) []model.Observation {
	seen := make(map[string]bool, len(obs))
	out := make([]model.Observation, 0, len(obs))
	for _, o := range obs {
		if seen[o.ID] {
			continue
		}
		seen[o.ID] = true
		out = append(out, o)
	}
	return out
}

func (c *run) collectPod(ctx context.Context, scope *collect.ScopePlan, ns, name string) ([]model.Observation, []model.SourceRef, error) {
	pod, err := c.client.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		c.unread(err, "pods", ns)
		return nil, nil, fmt.Errorf("get pod %s/%s: %w", ns, name, err)
	}
	refs := []model.SourceRef{{
		System: "k8s",
		Query:  fmt.Sprintf("GET /api/v1/namespaces/%s/pods/%s", ns, name),
	}}
	c.noteOwner("pod", ns, name, pod.ObjectMeta)
	res := model.ResourceRef{Kind: "pod", Namespace: ns, Name: name}
	state := podStateObservation(pod, res, refs[0], c.now)
	if l := c.injectedRefs(ctx, pod); len(l) > 0 {
		state.Payload["injected_refs"] = l
		state = collect.NewObservation(state.Kind, state.Source, state.Timestamp, res, state.Payload, 1.0)
	}
	obs := []model.Observation{state}
	// Owner chain: emit one resource.owner observation per hop so the graph
	// builder can link Pod ← ReplicaSet ← Deployment (or Pod ← Deployment).
	obs = append(obs, c.ownerChainObservations(ctx, pod, res, refs[0])...)
	// Scope expansion: fetch the top-level controller's state (Deployment /
	// StatefulSet / DaemonSet) so a pod-target investigation can surface
	// "the owning workload changed".
	obs = append(obs, c.controllerStateObservation(ctx, pod, refs[0], scope.Window)...)
	// Storage + routing context: PVCs backing the pod's volumes, services
	// selecting the pod, and the HPA that manages it (v0.3 analyzers).
	obs = append(obs, c.pvcObservations(ctx, pod, res, refs[0])...)
	obs = append(obs, c.serviceObservations(ctx, pod, res, refs[0])...)
	obs = append(obs, c.hpaObservations(ctx, pod, res, refs[0])...)
	obs = append(obs, c.dependencyObservations(ctx, pod, res, refs[0])...)
	obs = append(obs, c.dnsBlocked(ctx, pod, res, refs[0])...)
	obs = append(obs, c.placementObservation(ctx, pod, res)...)
	obs = append(obs, c.unseenByScheduler(ctx, pod, res)...)
	obs = append(obs, c.budgetObservations(ctx, pod)...)
	obs = append(obs, c.customObservations(ctx, pod, res, scope.Logs)...)

	if o, ok := terminatingObservation(pod, res, refs[0], c.now); ok {
		obs = append(obs, o)
	}

	// Container specs + states.
	for i := range pod.Spec.Containers {
		ctr := &pod.Spec.Containers[i]
		obs = append(obs, c.containerSpec(ctx, pod, ctr, res, refs[0], false))
		obs = append(obs, containerStateObservation(pod, ctr, res, refs[0], false, c.now))
		obs = append(obs, previousTermination(pod, ctr.Name, res, refs[0], scope.Window)...)
	}
	for i := range pod.Spec.InitContainers {
		ctr := &pod.Spec.InitContainers[i]
		obs = append(obs, c.containerSpec(ctx, pod, ctr, res, refs[0], true))
		obs = append(obs, containerStateObservation(pod, ctr, res, refs[0], true, c.now))
	}

	// Events touching this pod (window-filtered).
	evs, err := c.eventsFor(ctx, ns, "Pod", name, scope.Window)
	if err == nil {
		obs = append(obs, evs...)
	} else {
		refs = append(refs, model.SourceRef{System: "k8s", Query: "list events", RawRef: err.Error()})
	}

	// Node state (RUNS_ON edge source + node-pressure contradiction evidence).
	if pod.Spec.NodeName != "" {
		node, nerr := c.node(ctx, pod.Spec.NodeName)
		if nerr == nil {
			obs = append(obs, nodeObservations(node, refs[0])...)
		}
		c.unread(nerr, "nodes", "")
		if killed(pod) {
			obs = append(obs, c.nodeEventsOf(ctx, pod.Spec.NodeName, scope.Window)...)
		}
	}

	// Logs: Stage B, on demand, capped.
	if scope.Logs || scope.WantsHint("logs") {
		logs := c.logSnippets(ctx, scope, pod, res, refs[0])
		obs = append(obs, logs...)
		obs = append(obs, c.mountObservations(ctx, pod, res, refs[0], logs)...)
		obs = append(obs, c.absentName(ctx, pod, res, refs[0], logs, obs)...)
	}
	return obs, refs, nil
}

// killed reports a container that SIGKILL ended, and not its memory limit. Only then can
// the events of the node say more about the pod.
func killed(pod *corev1.Pod) bool {
	return slices.ContainsFunc(pod.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
		for _, t := range []*corev1.ContainerStateTerminated{s.State.Terminated, s.LastTerminationState.Terminated} {
			if t != nil && t.ExitCode == 137 && t.Reason != "OOMKilled" {
				return true
			}
		}
		return false
	})
}

// nodeEventsOf reads the events of a node that can explain a SIGKILL.
func (c *run) nodeEventsOf(ctx context.Context, name string, w api.Window) (out []model.Observation) {
	evs, _ := c.eventsFor(ctx, nodeEvents, "Node", name, w) // a refused read is noted there
	for _, e := range evs {
		if o := collect.NewObservation(e.Kind, e.Source, e.Timestamp, model.ResourceRef{Kind: "node", Name: name}, e.Payload, 1.0); analyze.EndsProcesses(o) {
			out = append(out, o)
		}
	}
	return out
}

func (c *run) collectDeployment(ctx context.Context, scope *collect.ScopePlan, ns, name string) ([]model.Observation, []model.SourceRef, error) {
	dep, err := c.deployment(ctx, ns, name)
	if err != nil {
		c.unread(err, "deployments", ns)
		return nil, nil, fmt.Errorf("get deployment %s/%s: %w", ns, name, err)
	}
	c.noteOwner("deployment", ns, name, dep.ObjectMeta)
	refs := []model.SourceRef{{
		System: "k8s",
		Query:  fmt.Sprintf("GET /apis/apps/v1/namespaces/%s/deployments/%s", ns, name),
	}}
	depRes := model.ResourceRef{Kind: "deployment", Namespace: ns, Name: name}
	obs := []model.Observation{c.deploymentState(ctx, dep, depRes, refs[0])}

	// Events on the deployment itself.
	evs, err := c.eventsFor(ctx, ns, "Deployment", name, scope.Window)
	if err == nil {
		obs = append(obs, evs...)
	}

	// Owner chain: Deployment → ReplicaSets → Pods.
	var mine []*corev1.Pod
	sets, err := c.replicaSetsOf(ctx, dep)
	if err == nil {
		obs = append(obs, c.rolloutObservations(ctx, dep, depRes, refs[0], scope.Window)...)
		for _, rs := range sets {
			// A pod that could not be created leaves its reason only here.
			if evs, eerr := c.eventsFor(ctx, ns, "ReplicaSet", rs.Name, scope.Window); eerr == nil {
				obs = append(obs, evs...)
			}
			pods, perr := c.podsInNamespace(ctx, ns)
			if perr != nil {
				continue
			}
			for j := range pods {
				if ownedBy(pods[j].OwnerReferences, "ReplicaSet", rs.UID) {
					mine = append(mine, &pods[j])
				}
			}
		}
		o, r := c.collectPods(ctx, scope, mine)
		return append(obs, o...), append(refs, r...), nil
	}
	// Without the ReplicaSets, the names of the pods still tell whose they are.
	pods, _ := c.podsInNamespace(ctx, ns)
	for i := range pods {
		if p := &pods[i]; len(p.OwnerReferences) > 0 && p.OwnerReferences[0].Kind == "ReplicaSet" && WorkloadName(p) == name {
			mine = append(mine, p)
		}
	}
	o, r := c.collectPods(ctx, scope, mine)
	return append(obs, o...), append(refs, r...), nil
}

// collectOwned investigates the pods a StatefulSet or DaemonSet owns directly.
func (c *run) collectOwned(ctx context.Context, scope *collect.ScopePlan, kind, ns, name string) ([]model.Observation, []model.SourceRef, error) {
	w := c.ownedState(ctx, kind, ns, name, scope.Window)
	lower := strings.ToLower(kind)
	if w.err != nil {
		c.unread(w.err, lower+"s", ns)
		return nil, nil, fmt.Errorf("get %s %s/%s: %w", lower, ns, name, w.err)
	}
	refs := []model.SourceRef{{System: "k8s", Query: fmt.Sprintf("GET /apis/apps/v1/namespaces/%s/%ss/%s", ns, lower, name)}}
	obs, err := c.eventsFor(ctx, ns, kind, name, scope.Window)
	if err != nil {
		refs = append(refs, model.SourceRef{System: "k8s", Query: "list events", RawRef: err.Error()})
	}
	obs = append(obs, w.obs...)
	pods, err := c.podsInNamespace(ctx, ns)
	if err != nil {
		return obs, refs, fmt.Errorf("list pods in namespace %s: %w", ns, err)
	}
	o, r := c.collectPods(ctx, scope, ownedPods(pods, kind, w.uid))
	return append(obs, o...), append(refs, r...), nil
}

// collectService investigates a service through the pods behind it. Broken pods
// go first, so the pod cap never hides the failure.
func (c *run) collectService(ctx context.Context, scope *collect.ScopePlan, ns, name string) ([]model.Observation, []model.SourceRef, error) {
	svc, err := c.client.CoreV1().Services(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		c.unread(err, "services", ns)
		return nil, nil, fmt.Errorf("get service %s/%s: %w", ns, name, err)
	}
	c.noteOwner("service", ns, name, svc.ObjectMeta)
	refs := []model.SourceRef{{System: "k8s", Query: fmt.Sprintf("GET /api/v1/namespaces/%s/services/%s", ns, name)}}
	pods := c.podsSelectedBy(ctx, svc)
	sort.SliceStable(pods, func(i, j int) bool { return PodProblem(pods[i]) != "" && PodProblem(pods[j]) == "" })
	obs, more := c.collectPods(ctx, scope, pods[:min(len(pods), maxServicePods)])
	refs = append(refs, more...)
	obs = append(obs, c.loadBalancerObservations(ctx, svc, refs[0], scope.Window)...)
	obs = append(obs, c.inFront(ctx, svc)...)
	// A service without a selector gets its endpoints from somewhere else, so
	// "no matching pods" says nothing about it.
	if len(svc.Spec.Selector) > 0 && svc.Spec.Type != corev1.ServiceTypeExternalName {
		obs = append(obs, c.serviceState(ctx, svc, refs[0])...)
	}
	return obs, refs, nil
}

// blastRadius lists the workloads that call the target. It is skipped for a
// namespace, which contains them all, and for a node, which nobody calls.
func (c *run) blastRadius(ctx context.Context, t model.ResourceRef, obs []model.Observation) []model.Observation {
	ns := t.Namespace
	if k := model.CanonicalKind(t.Kind); k == "" || k == "namespace" || k == "node" {
		return nil
	}
	names := map[string]bool{}
	for _, o := range obs {
		if o.Kind == "pod.state" {
			names[o.Resource.Name] = true
		}
	}
	var targets []*corev1.Pod
	pods, _ := c.podsInNamespace(ctx, ns)
	for i := range pods {
		if names[pods[i].Name] {
			targets = append(targets, &pods[i])
		}
	}
	return c.dependentObservations(ctx, ns, targets, model.SourceRef{System: "k8s", Query: "pods that reference the target's services"})
}

func (c *run) collectNamespace(ctx context.Context, scope *collect.ScopePlan, ns string) ([]model.Observation, []model.SourceRef, error) {
	pods, err := c.client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{Limit: namespacePodCap})
	if err != nil {
		c.unread(err, "pods", ns)
		return nil, nil, fmt.Errorf("list pods in namespace %s: %w", ns, err)
	}
	var refs []model.SourceRef
	obs := append(c.namespaceObservations(ctx, ns), c.podlessObservations(ctx, scope, ns)...)
	// First, because it covers the routes in front of every service below.
	routes, _ := c.allRoutes(ctx, ns)
	obs = append(obs, routes...)
	if list, lerr := c.servicesInNamespace(ctx, ns); lerr == nil {
		for i := range list {
			c.fronted[ns+"/"+list[i].Name] = true
		}
	}
	if len(pods.Items)+len(obs) == 0 && ns != "" {
		// An empty list is also what a namespace that does not exist gives.
		if _, err := c.client.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return nil, nil, fmt.Errorf("get namespace %s: %w", ns, err)
		}
	}
	all := make([]*corev1.Pod, len(pods.Items))
	for i := range all {
		all[i] = &pods.Items[i]
	}
	o, r := c.collectPods(ctx, scope, all)
	return append(obs, o...), append(refs, r...), nil
}

// ownerChainObservations resolves the pod's owner (and the owner's owner, e.g.
// ReplicaSet → Deployment) so the graph can build full OWNS chains.
func (c *run) ownerChainObservations(ctx context.Context, pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef) []model.Observation {
	var obs []model.Observation
	for _, owner := range pod.OwnerReferences {
		ownerRes := model.ResourceRef{Kind: owner.Kind, Namespace: pod.Namespace, Name: owner.Name}
		obs = append(obs, collect.NewObservation(
			"resource.owner",
			ref,
			pod.CreationTimestamp.Time,
			res,
			map[string]any{"owner_kind": owner.Kind, "owner_name": owner.Name},
			1.0,
		))
		// One more hop up for ReplicaSet → Deployment (cheap single GET).
		if owner.Kind == "ReplicaSet" {
			rs, err := c.replicaSet(ctx, pod.Namespace, owner.Name)
			if err != nil {
				c.unread(err, "replicasets", pod.Namespace)
				continue
			}
			for _, rsOwner := range rs.OwnerReferences {
				ts := rs.CreationTimestamp.Time
				if ts.IsZero() {
					ts = pod.CreationTimestamp.Time
				}
				obs = append(obs, collect.NewObservation(
					"resource.owner",
					ref,
					ts,
					ownerRes,
					map[string]any{"owner_kind": rsOwner.Kind, "owner_name": rsOwner.Name},
					1.0,
				))
			}
		}
	}
	return obs
}

// pvcObservations fetches the PersistentVolumeClaims backing the pod's
// volumes and normalizes their binding state.
func (c *run) pvcObservations(ctx context.Context, pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef) []model.Observation {
	var obs []model.Observation
	for _, vol := range pod.Spec.Volumes {
		if vol.PersistentVolumeClaim == nil {
			continue
		}
		name := vol.PersistentVolumeClaim.ClaimName
		pvc, err := c.client.CoreV1().PersistentVolumeClaims(pod.Namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			c.unread(err, "persistentvolumeclaims", pod.Namespace)
			continue
		}
		pvcRes := model.ResourceRef{Kind: "pvc", Namespace: pod.Namespace, Name: name}
		evs, everr := c.eventsFor(ctx, pod.Namespace, "PersistentVolumeClaim", name, api.Window{})
		payload := map[string]any{
			"phase":       string(pvc.Status.Phase),
			"requested":   pvc.Spec.Resources.Requests.Storage().String(),
			"capacity":    pvc.Status.Capacity.Storage().String(),
			"volume_name": pvc.Spec.VolumeName,
			"pod":         pod.Name,
		}
		if pvc.Status.Phase == corev1.ClaimPending {
			payload["age_seconds"] = secondsSince(pvc.CreationTimestamp.Time, c.now)
			c.recordProvisioner(ctx, provisionerOf(pvc, evs), payload)
			if c.unseen(pod) && c.waitsForScheduler(ctx, pvc, evs) {
				payload["waits_for_scheduler"] = true
			}
		}
		obs = append(obs, collect.NewObservation(
			"pvc.state",
			ref,
			pvc.CreationTimestamp.Time,
			pvcRes,
			payload,
			1.0,
		))
		// Binding failures arrive as events on the PVC itself.
		if everr == nil {
			obs = append(obs, evs...)
		}
	}
	return obs
}

// serviceObservations finds Services whose selector matches the pod and
// normalizes their endpoints state (the 503 / selector-mismatch context).
func (c *run) serviceObservations(ctx context.Context, pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef) []model.Observation {
	services, err := c.servicesInNamespace(ctx, pod.Namespace)
	if err != nil {
		return nil
	}
	var obs []model.Observation
	for i := range services {
		svc := &services[i]
		if len(svc.Spec.Selector) == 0 {
			continue
		}
		if !labelsMatch(svc.Spec.Selector, pod.Labels) {
			continue
		}
		obs = append(obs, c.serviceState(ctx, svc, ref)...)
		obs = append(obs, c.inFront(ctx, svc)...)
	}
	return obs
}

// serviceState is empty when the endpoints are not known. "0 ready" would blame
// a service that may be fine.
func (c *run) serviceState(ctx context.Context, svc *corev1.Service, ref model.SourceRef) []model.Observation {
	ready, total, known := c.endpointsCount(ctx, svc)
	if !known {
		return nil
	}
	pods := c.podsSelectedBy(ctx, svc)
	_, unlisted := c.podsInNamespace(ctx, svc.Namespace)
	payload := map[string]any{
		"selector":        svc.Spec.Selector,
		"matching_pods":   len(pods),
		"ready_endpoints": ready,
		"total_endpoints": total,
		"ports":           len(svc.Spec.Ports),
	}
	if named, numbers := unmatchedPorts(svc, pods); len(named)+len(numbers) > 0 {
		payload["missing_port_names"], payload["undeclared_ports"] = named, numbers
	}
	portFacts(svc, pods, payload)
	if unlisted != nil {
		delete(payload, "matching_pods")
	} else if len(pods) == 0 {
		c.scaledToZero(ctx, svc.Namespace, svc.Spec.Selector, payload)
	}
	return []model.Observation{collect.NewObservation(
		"service.state",
		ref,
		svc.CreationTimestamp.Time,
		model.ResourceRef{Kind: "service", Namespace: svc.Namespace, Name: svc.Name},
		payload,
		1.0,
	)}
}

// hpaObservations finds the HorizontalPodAutoscaler managing the pod's
// workload (via owner chain) and normalizes its scaling state.
func (c *run) hpaObservations(ctx context.Context, pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef) []model.Observation {
	controller := c.topControllerName(ctx, pod)
	if controller == "" {
		return nil
	}
	hpas, err := collect.List(ctx, "horizontalpodautoscalers/"+pod.Namespace, func() (*autoscalingv2.HorizontalPodAutoscalerList, error) {
		return c.client.AutoscalingV2().HorizontalPodAutoscalers(pod.Namespace).List(ctx, metav1.ListOptions{})
	})
	if err != nil {
		c.unread(err, "horizontalpodautoscalers", pod.Namespace)
		return nil
	}
	var obs []model.Observation
	for i := range hpas.Items {
		hpa := &hpas.Items[i]
		if hpa.Spec.ScaleTargetRef.Name != controller {
			continue
		}
		current := int64(hpa.Status.CurrentReplicas)
		desired := int64(hpa.Status.DesiredReplicas)
		minReplicas := int64(1)
		if hpa.Spec.MinReplicas != nil {
			minReplicas = int64(*hpa.Spec.MinReplicas)
		}
		payload := map[string]any{
			"min_replicas":     minReplicas,
			"max_replicas":     int64(hpa.Spec.MaxReplicas),
			"current_replicas": current,
			"desired_replicas": desired,
			"target":           hpa.Spec.Metrics,
			"workload":         controller,
			"at_max":           current >= int64(hpa.Spec.MaxReplicas),
		}
		if cond := HPAProblem(hpa, c.now); cond != nil {
			payload["inactive"] = map[string]any{"type": string(cond.Type), "reason": cond.Reason, "message": cond.Message}
		}
		obs = append(obs, collect.NewObservation("hpa.state", ref, hpa.CreationTimestamp.Time,
			model.ResourceRef{Kind: "hpa", Namespace: pod.Namespace, Name: hpa.Name}, payload, 1.0))
	}
	return obs
}

// HPAGrace is how long an autoscaler may be without a reading.
const HPAGrace = 3 * time.Minute

// HPAProblem returns the condition that keeps an autoscaler from working, or nil.
// A new one has no metrics for the first minute, and one that is switched off by
// zero replicas is not broken.
func HPAProblem(hpa *autoscalingv2.HorizontalPodAutoscaler, now time.Time) *autoscalingv2.HorizontalPodAutoscalerCondition {
	if now.Sub(hpa.CreationTimestamp.Time) < time.Minute {
		return nil
	}
	for i := range hpa.Status.Conditions {
		cond := &hpa.Status.Conditions[i]
		if now.Sub(cond.LastTransitionTime.Time) < HPAGrace {
			continue // one missed reading is normal
		}
		if cond.Status == corev1.ConditionFalse && cond.Reason != "ScalingDisabled" &&
			(cond.Type == autoscalingv2.ScalingActive || cond.Type == autoscalingv2.AbleToScale) {
			return cond
		}
	}
	return nil
}

// servicesInNamespace lists a namespace's services, cached per Collect call.
func (c *run) servicesInNamespace(ctx context.Context, ns string) ([]corev1.Service, error) {
	if cached, ok := c.services[ns]; ok {
		return cached, nil
	}
	list, err := collect.List(ctx, "services/"+ns, func() (*corev1.ServiceList, error) {
		return c.client.CoreV1().Services(ns).List(ctx, metav1.ListOptions{})
	})
	if err != nil {
		c.unread(err, "services", ns)
		return nil, err
	}
	c.services[ns] = list.Items
	return list.Items, nil
}

// endpointsCount reads the Endpoints object matching a Service. When that is
// refused, the pods behind the service are counted, which gives the same numbers.
// known is false when those cannot be listed either.
func (c *run) endpointsCount(ctx context.Context, svc *corev1.Service) (ready, total int, known bool) {
	ep, err := c.endpoints(ctx, svc.Namespace, svc.Name)
	if apierrors.IsNotFound(err) {
		// Kubernetes writes Endpoints only for a Service with a selector. Without
		// one, an EndpointSlice can hold the addresses, and nobody read that.
		return 0, 0, len(svc.Spec.Selector) > 0
	}
	if err != nil {
		c.unread(err, "endpoints", svc.Namespace)
		if _, lerr := c.podsInNamespace(ctx, svc.Namespace); lerr != nil || len(svc.Spec.Selector) == 0 {
			return 0, 0, false
		}
		for _, p := range c.podsSelectedBy(ctx, svc) {
			if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed || p.DeletionTimestamp != nil {
				continue
			}
			total++
			if podReady(p) || svc.Spec.PublishNotReadyAddresses {
				ready++
			}
		}
		return ready, total, true
	}
	for _, subset := range ep.Subsets {
		ready += len(subset.Addresses)
		total += len(subset.Addresses) + len(subset.NotReadyAddresses)
	}
	return ready, total, true
}

func podReady(p *corev1.Pod) bool {
	for _, cond := range p.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return p.Status.Phase == corev1.PodRunning && PodProblem(p) == ""
}

// topControllerName walks the owner chain to the top-level controller name
// (Deployment/StatefulSet/DaemonSet), or "" if none.
func (c *run) topControllerName(ctx context.Context, pod *corev1.Pod) string {
	if len(pod.OwnerReferences) == 0 {
		return ""
	}
	owner := pod.OwnerReferences[0]
	for hops := 0; hops < 3; hops++ {
		switch owner.Kind {
		case "ReplicaSet":
			rs, err := c.replicaSet(ctx, pod.Namespace, owner.Name)
			if err != nil || len(rs.OwnerReferences) == 0 {
				c.unread(err, "replicasets", pod.Namespace)
				return ""
			}
			owner = rs.OwnerReferences[0]
		case "Deployment", "StatefulSet", "DaemonSet":
			return owner.Name
		default:
			return ""
		}
	}
	return ""
}

func labelsMatch(selector, labels map[string]string) bool {
	for k, v := range selector {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// controllerStateObservation walks the owner chain to the top-level
// controller and emits its state: a Deployment with its last rollout, or a Job.
func (c *run) controllerStateObservation(ctx context.Context, pod *corev1.Pod, ref model.SourceRef, window api.Window) []model.Observation {
	if len(pod.OwnerReferences) == 0 {
		return nil
	}
	// Walk up: pod → RS → Deployment (max 3 hops).
	owner := pod.OwnerReferences[0]
	ns := pod.Namespace
	for hops := 0; hops < 3; hops++ {
		switch owner.Kind {
		case "ReplicaSet":
			rs, err := c.replicaSet(ctx, ns, owner.Name)
			if err != nil || len(rs.OwnerReferences) == 0 {
				c.unread(err, "replicasets", ns)
				return nil
			}
			owner = rs.OwnerReferences[0]
		case "Deployment":
			dep, err := c.deployment(ctx, ns, owner.Name)
			if err != nil {
				c.unread(err, "deployments", ns)
				return nil
			}
			c.noteOwner("deployment", ns, owner.Name, dep.ObjectMeta)
			depRes := model.ResourceRef{Kind: "deployment", Namespace: ns, Name: owner.Name}
			out := []model.Observation{c.deploymentState(ctx, dep, depRes, ref)}
			return append(out, c.rolloutObservations(ctx, dep, depRes, ref, window)...)
		case "Job":
			return c.jobObservations(ctx, ns, owner.Name, window)
		case "StatefulSet", "DaemonSet":
			w := c.ownedState(ctx, owner.Kind, ns, owner.Name, window)
			c.unread(w.err, strings.ToLower(owner.Kind)+"s", ns)
			return w.obs
		default:
			return nil
		}
	}
	return nil
}

// eventsFor lists events whose involved object matches, filtered by window.
func (c *run) eventsFor(ctx context.Context, ns, kind, name string, w api.Window) ([]model.Observation, error) {
	events, ok := c.events[ns]
	if !ok {
		list, lerr := collect.List(ctx, "events/"+ns, func() (*corev1.EventList, error) {
			return c.client.CoreV1().Events(ns).List(ctx, metav1.ListOptions{})
		})
		events.err = lerr
		c.unread(lerr, "events", ns)
		if lerr == nil {
			events.items = list.Items
		}
		c.events[ns] = events
	}
	if events.err != nil {
		return nil, events.err
	}
	ref := model.SourceRef{System: "k8s", Query: fmt.Sprintf("list events (involved=%s/%s)", kind, name)}
	var obs []model.Observation
	for i := range events.items {
		ev := &events.items[i]
		if ev.InvolvedObject.Kind != kind || ev.InvolvedObject.Name != name {
			continue
		}
		ts := eventTime(ev)
		if !w.Contains(ts) {
			continue
		}
		message, combined := collect.EventMessage(ev.Message)
		payload := map[string]any{
			"type":    ev.Type,
			"reason":  ev.Reason,
			"message": message,
			"count":   ev.Count,
		}
		if combined { // the count is that of many texts
			payload["combined"] = true
		}
		obs = append(obs, collect.NewObservation(
			"event.recorded",
			ref,
			ts,
			model.ResourceRef{Kind: strings.ToLower(kind), Namespace: ns, Name: name},
			payload,
			1.0,
		))
	}
	return obs, nil
}

// logSnippets tails container logs (capped). Collected when the scope asks
// for logs OR an analyzer requested them via the adaptive loop
// (ScopePlan.EvidenceRequests with QueryHint "logs").
func (c *run) logSnippets(ctx context.Context, scope *collect.ScopePlan, pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef) []model.Observation {
	logsWanted := scope.Logs || scope.WantsHint("logs")
	if !logsWanted {
		return nil
	}
	tail := scope.MaxLogLines
	if tail <= 0 {
		tail = DefaultMaxLogLines
	}
	var obs []model.Observation
	// Logs of a finished init container say nothing about a failure.
	names := make([]string, 0, len(pod.Spec.Containers))
	for _, st := range pod.Status.InitContainerStatuses {
		if t := st.State.Terminated; t == nil || t.ExitCode != 0 {
			names = append(names, st.Name)
		}
	}
	for _, ctr := range pod.Spec.Containers {
		names = append(names, ctr.Name)
	}
	for _, name := range names {
		// A container that is up again after a crash logs its new start. What
		// it said before the crash is in the log of the previous one.
		previous := restartedAfterCrash(pod, name, scope.Window)
		lines, err := c.readLog(ctx, pod, name, tail, previous)
		if err != nil && previous && !errors.Is(err, context.DeadlineExceeded) {
			// The old log can be gone already. The current one is still useful.
			previous = false
			lines, err = c.readLog(ctx, pod, name, tail, false)
		}
		if err != nil {
			// A container that has not started has no log. That is no gap.
			if !apierrors.IsBadRequest(err) {
				c.unreadFor(err, "pods/log", pod.Namespace, lost("pods/log"), needTrouble)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				break // the node does not answer, for no container
			}
			continue
		}
		text := strings.TrimSpace(string(lines))
		if text == "" {
			continue
		}
		split := strings.Split(text, "\n")
		if len(split) > tail {
			split = split[len(split)-tail:]
		}
		start := pod.Status.StartTime
		ts := time.Now().Add(-5 * time.Minute)
		if start != nil {
			ts = start.Time
		}
		obs = append(obs, collect.NewObservation(
			"log.snippet",
			model.SourceRef{System: "k8s", Query: fmt.Sprintf("GET /api/v1/namespaces/%s/pods/%s/log?container=%s&tailLines=%d", pod.Namespace, pod.Name, name, tail)},
			ts,
			res,
			map[string]any{"container": name, "lines": split, "line_count": len(split), "truncated": false, "previous": previous},
			1.0,
		))
	}
	return obs
}

// readLog asks the node of the pod, through the API server. A node that is gone does
// not answer, and a few hundred lines never take long.
func (c *run) readLog(ctx context.Context, pod *corev1.Pod, container string, tail int, previous bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, logTimeout)
	defer cancel()
	return c.client.CoreV1().Pods(pod.Namespace).
		GetLogs(pod.Name, &corev1.PodLogOptions{Container: container, TailLines: int64Ptr(int64(tail)), Previous: previous}).
		Do(ctx).Raw()
}

func podStateObservation(pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef, now time.Time) model.Observation {
	ts := pod.CreationTimestamp.Time
	if pod.Status.StartTime != nil {
		ts = pod.Status.StartTime.Time
	}
	ownerKind, ownerName := "", ""
	for _, ref := range pod.OwnerReferences {
		ownerKind, ownerName = ref.Kind, ref.Name
		break
	}
	restarts := int32(0)
	for _, s := range pod.Status.ContainerStatuses {
		restarts += s.RestartCount
	}
	payload := map[string]any{
		"phase":      string(pod.Status.Phase),
		"reason":     pod.Status.Reason,
		"message":    pod.Status.Message,
		"node":       pod.Spec.NodeName,
		"owner_kind": ownerKind,
		"owner_name": ownerName,
		"restarts":   restarts,
		// How old the pod was when it was looked at. Without it, a pod
		// that is still starting cannot be told from one that is stuck.
		"age_seconds": secondsSince(ts, now),
	}
	if EndedByNode(pod) {
		payload["ended_by_node"] = true
	}
	if waitsForImage(pod) != nil {
		payload["pull_secrets"] = pullSecrets(pod)
	}
	if gates, why := closedGates(pod); len(gates) > 0 {
		payload["closed_gates"] = gates
		if why != "" {
			payload["gate_message"] = why
		}
	}
	if pod.Status.Phase == corev1.PodFailed {
		payload["failed_seconds"], payload["own_failure"] = secondsSince(FailedAt(pod), now), OwnFailure(pod)
	}
	if h := RevisionHash(pod); h != "" {
		payload["revision_hash"] = h
	}
	if at := UnreadySince(pod); !at.IsZero() {
		payload["unready_since"] = at.UTC().Format(time.RFC3339)
	}
	return collect.NewObservation("pod.state", ref, ts, res, payload, 1.0)
}

// UnreadySince is when the pod stopped being ready, never got ready or began to crash, and zero for one
// that is ready or does not say. A node that goes down marks only the pods that were
// ready, so an earlier time belongs to a fault that was there before.
func UnreadySince(p *corev1.Pod) time.Time {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status != corev1.ConditionTrue {
			return firstCrash(p, c.LastTransitionTime.Time)
		}
	}
	return time.Time{}
}

// firstCrash goes back to when a crash loop began. Each restart makes the pod ready for a
// moment, so the time of that change is only the one of the last crash. The kubelet waits
// longer before each restart, so their number says how long it takes at least.
func firstCrash(p *corev1.Pod, unready time.Time) time.Time {
	first := unready
	for _, s := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		t := s.LastTerminationState.Terminated
		if t == nil || t.ExitCode == 0 || t.Reason == "Unknown" { // Unknown is a node that went down
			continue
		}
		w, r := s.State.Waiting, s.State.Running
		if (w == nil || w.Reason != "CrashLoopBackOff") && (r == nil || unready.Sub(r.StartedAt.Time) >= analyze.StartupGrace*time.Second) {
			continue
		}
		at := t.FinishedAt.Time
		for i, wait := int32(1), 10*time.Second; i < s.RestartCount && wait < backOff(w); i++ {
			at, wait = at.Add(-wait), min(2*wait, 5*time.Minute)
			if at.Before(p.CreationTimestamp.Time) {
				at = p.CreationTimestamp.Time
				break
			}
		}
		if at.Before(first) {
			first = at
		}
	}
	return first
}

var backOffRE = regexp.MustCompile(`^back-off (\S+) restarting`)

// backOff is the wait that the kubelet is at. A short one says that the loop is young, and
// that the other restarts are of another time.
func backOff(w *corev1.ContainerStateWaiting) time.Duration {
	if w != nil {
		if m := backOffRE.FindStringSubmatch(w.Message); m != nil {
			if d, err := time.ParseDuration(m[1]); err == nil && d < 5*time.Minute {
				return d
			}
		}
	}
	return time.Hour // at its longest, or not known
}

// closedGates lists the readiness gates that are not open, when they are the
// only thing that keeps the pod from being ready, and what the controller of the
// first one says.
func closedGates(pod *corev1.Pod) (out []string, why string) {
	if pod.Status.Phase != corev1.PodRunning || pod.DeletionTimestamp != nil {
		return nil, ""
	}
	for i := range pod.Status.ContainerStatuses {
		if !pod.Status.ContainerStatuses[i].Ready {
			return nil, ""
		}
	}
	set := map[corev1.PodConditionType]corev1.PodCondition{}
	for _, cond := range pod.Status.Conditions {
		set[cond.Type] = cond
	}
	for _, g := range pod.Spec.ReadinessGates {
		cond, known := set[g.ConditionType]
		if cond.Status == corev1.ConditionTrue {
			continue
		}
		if known && len(out) == 0 {
			if why = strings.Trim(cond.Reason+": "+cond.Message, ": "); why == "" {
				why = "status " + string(cond.Status)
			}
		}
		out = append(out, string(g.ConditionType))
	}
	return out, why
}

func (c *run) containerSpec(ctx context.Context, pod *corev1.Pod, ctr *corev1.Container, res model.ResourceRef, ref model.SourceRef, init bool) model.Observation {
	ts := pod.CreationTimestamp.Time
	if pod.Status.StartTime != nil {
		ts = pod.Status.StartTime.Time
	}
	payload := map[string]any{
		"container": ctr.Name,
		"image":     ctr.Image,
		"limits":    resourceMap(ctr.Resources.Limits),
		"requests":  resourceMap(ctr.Resources.Requests),
	}
	if init {
		payload["init"] = true
	}
	if p := probeFacts(ctr); len(p) > 0 {
		payload["probes"] = p
	}
	if l := c.injections(ctx, pod, ctr); len(l) > 0 {
		payload["injected"] = l
	}
	if l := secretRefs(pod, ctr); len(l) > 0 {
		payload["secret_refs"] = l
	}
	if l := c.configMounts(ctx, pod, ctr); len(l) > 0 {
		payload["config_mounts"] = l
	}
	if readOnlyRoot(ctr) {
		payload["read_only_root"] = true
		if l := volumePaths(pod, ctr); len(l) > 0 {
			payload["volume_paths"] = l
		}
	}
	return collect.NewObservation("container.spec", ref, ts, res, payload, 1.0)
}

// probeFacts says how long a container has until a probe kills it. The command
// or path of a probe is not recorded.
func probeFacts(ctr *corev1.Container) []map[string]any {
	var out []map[string]any
	for _, p := range []struct {
		kind  string
		probe *corev1.Probe
	}{{"startup", ctr.StartupProbe}, {"liveness", ctr.LivenessProbe}} {
		if p.probe == nil {
			continue
		}
		period, failures := p.probe.PeriodSeconds, p.probe.FailureThreshold
		if period == 0 {
			period = 10
		}
		if failures == 0 {
			failures = 3
		}
		out = append(out, map[string]any{"type": p.kind, "budget_seconds": p.probe.InitialDelaySeconds + period*failures})
	}
	// Of the readiness probe only the delay counts, because it never kills a container.
	if r := ctr.ReadinessProbe; r != nil && r.InitialDelaySeconds > 0 {
		out = append(out, map[string]any{"type": "readiness", "delay_seconds": r.InitialDelaySeconds})
	}
	return out
}

func containerStateObservation(pod *corev1.Pod, ctr *corev1.Container, res model.ResourceRef, ref model.SourceRef, init bool, now time.Time) model.Observation {
	base := map[string]any{"container": ctr.Name}
	statuses := pod.Status.ContainerStatuses
	if init {
		// Init containers report in their own list. Reading the wrong one
		// recorded every init container as waiting, forever.
		statuses = pod.Status.InitContainerStatuses
		base["init"] = true
		if ctr.RestartPolicy != nil && *ctr.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			base["sidecar"] = true // meant to keep running
		}
	}
	for _, st := range statuses {
		if st.Name != ctr.Name {
			continue
		}
		base["restarts"] = st.RestartCount
		if t := st.State.Terminated; t != nil {
			base["reason"] = t.Reason
			base["exit_code"] = t.ExitCode
			base["message"] = t.Message
			ts := t.FinishedAt.Time
			if ts.IsZero() {
				ts = pod.CreationTimestamp.Time
			}
			if t.Reason == "Completed" {
				base["finished_seconds"] = secondsSince(ts, now)
			}
			kind := "container.terminated"
			if init && t.ExitCode == 0 {
				// The normal end of an init container is not a termination
				// anyone should diagnose.
				kind = "container.completed"
			}
			return collect.NewObservation(kind, ref, ts, res, base, 1.0)
		}
		if w := st.State.Waiting; w != nil {
			base["reason"] = w.Reason
			base["message"] = w.Message
			if lt := st.LastTerminationState.Terminated; lt != nil {
				base["last_exit_code"] = lt.ExitCode
				base["last_reason"] = lt.Reason
			}
			ts := pod.CreationTimestamp.Time
			if pod.Status.StartTime != nil {
				ts = pod.Status.StartTime.Time
			}
			return collect.NewObservation("container.waiting", ref, ts, res, base, 1.0)
		}
		if r := st.State.Running; r != nil {
			base["started_at"] = r.StartedAt.Time.Format(time.RFC3339)
			ts := r.StartedAt.Time
			if ts.IsZero() {
				ts = pod.CreationTimestamp.Time
			}
			base["ready"] = st.Ready
			base["running_seconds"] = secondsSince(ts, now)
			return collect.NewObservation("container.running", ref, ts, res, base, 1.0)
		}
	}
	// No status yet (ContainerCreating): emit waiting with the phase reason.
	base["reason"] = string(pod.Status.Phase)
	ts := pod.CreationTimestamp.Time
	if pod.Status.StartTime != nil {
		ts = pod.Status.StartTime.Time
	}
	return collect.NewObservation("container.waiting", ref, ts, res, base, 1.0)
}

// previousTermination records how the container ended before its last restart.
// A container is in the terminated state only for a moment. After that it waits
// or runs again, and the kill that matters is in lastState alone. Only a
// termination inside the window counts, or an old one would be reported forever. A
// container that crashes regularly gets more time, see analyze.StillCounts.
func previousTermination(pod *corev1.Pod, container string, res model.ResourceRef, ref model.SourceRef, window api.Window) []model.Observation {
	for _, st := range pod.Status.ContainerStatuses {
		t := st.LastTerminationState.Terminated
		if st.Name != container || t == nil || st.State.Terminated != nil || t.FinishedAt.IsZero() {
			continue
		}
		age := window.End.Sub(pod.CreationTimestamp.Time)
		if !window.Contains(t.FinishedAt.Time) && !analyze.StillCounts(int64(st.RestartCount), window.End.Sub(t.FinishedAt.Time), age, 0) {
			continue
		}
		if t.ExitCode == 0 && t.Reason != "OOMKilled" {
			continue
		}
		return []model.Observation{collect.NewObservation("container.terminated", ref, t.FinishedAt.Time, res, map[string]any{
			"container": container,
			"reason":    t.Reason,
			"exit_code": t.ExitCode,
			"message":   t.Message,
			"restarts":  st.RestartCount,
			"previous":  true,

			"pod_age_seconds": int64(max(age, 0).Seconds()),
		}, 1.0)}
	}
	return nil
}

func deploymentStateObservation(dep *appsv1.Deployment, res model.ResourceRef, ref model.SourceRef, now time.Time) model.Observation {
	desired := int32(1)
	if dep.Spec.Replicas != nil {
		desired = *dep.Spec.Replicas
	}
	payload := map[string]any{
		"desired_replicas":   desired,
		"age_seconds":        secondsSince(dep.CreationTimestamp.Time, now),
		"replicas":           dep.Status.Replicas,
		"updated_replicas":   dep.Status.UpdatedReplicas,
		"available_replicas": dep.Status.AvailableReplicas,
		"conditions":         deploymentConditions(dep),
	}
	if limit, left := progressLeft(dep, now); left > 0 {
		payload["progress_deadline_seconds"], payload["progress_left_seconds"] = limit, left
	}
	if DeploymentReady(dep) {
		payload["all_ready"] = true
	}
	return collect.NewObservation("deployment.state", ref, dep.CreationTimestamp.Time, res, payload, 1.0)
}

// progressLeft is how long a rollout that still moves may go on. The controller counts
// from the last step forward.
func progressLeft(dep *appsv1.Deployment, now time.Time) (limit, left int64) {
	limit = 600
	if dep.Spec.ProgressDeadlineSeconds != nil {
		limit = int64(*dep.Spec.ProgressDeadlineSeconds)
	}
	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionTrue && c.Reason != "NewReplicaSetAvailable" && !c.LastUpdateTime.IsZero() {
			return limit, limit - secondsSince(c.LastUpdateTime.Time, now)
		}
	}
	return limit, 0
}

// StillStarting reports a pod whose own spec gives it more time: nothing in it failed, and
// each container that is not ready is inside of its startup probe or before its first
// readiness probe.
func StillStarting(p *corev1.Pod, now time.Time) bool {
	waits := false
	for _, st := range p.Status.ContainerStatuses {
		if st.RestartCount > 0 || st.State.Running == nil {
			return false
		}
		if st.Ready {
			continue
		}
		allowed := int64(0)
		for i := range p.Spec.Containers {
			if ctr := &p.Spec.Containers[i]; ctr.Name == st.Name {
				allowed = startAllowance(ctr)
			}
		}
		if secondsSince(st.State.Running.StartedAt.Time, now) >= allowed {
			return false
		}
		waits = true
	}
	return waits
}

func startAllowance(ctr *corev1.Container) (n int64) {
	for _, p := range probeFacts(ctr) {
		budget, _ := p["budget_seconds"].(int32)
		delay, _ := p["delay_seconds"].(int32)
		switch p["type"] {
		case "startup":
			return int64(budget)
		case "readiness":
			n = int64(delay)
		}
	}
	return n
}

func deploymentConditions(dep *appsv1.Deployment) []map[string]any {
	var out []map[string]any
	for _, c := range dep.Status.Conditions {
		out = append(out, map[string]any{
			"type":    string(c.Type),
			"status":  string(c.Status),
			"reason":  c.Reason,
			"message": c.Message,
		})
	}
	return out
}

func nodeObservations(node *corev1.Node, ref model.SourceRef) []model.Observation {
	res := model.ResourceRef{Kind: "node", Namespace: "", Name: node.Name}
	var obs []model.Observation
	for _, cond := range node.Status.Conditions {
		obs = append(obs, collect.NewObservation(
			"node.condition",
			ref,
			cond.LastTransitionTime.Time,
			res,
			map[string]any{"type": string(cond.Type), "status": string(cond.Status), "reason": cond.Reason, "message": cond.Message},
			1.0,
		))
	}
	obs = append(obs, collect.NewObservation(
		"node.capacity",
		ref,
		node.CreationTimestamp.Time,
		res,
		map[string]any{
			"memory": node.Status.Capacity.Memory().String(),
			"cpu":    node.Status.Capacity.Cpu().String(),
		},
		1.0,
	))
	return obs
}

func ownedBy(refs []metav1.OwnerReference, kind string, uid types.UID) bool {
	for _, r := range refs {
		if r.Kind == kind && r.UID == uid {
			return true
		}
	}
	return false
}

func eventTime(ev *corev1.Event) time.Time {
	if !ev.LastTimestamp.Time.IsZero() {
		return ev.LastTimestamp.Time
	}
	return ev.CreationTimestamp.Time
}

func resourceMap(list corev1.ResourceList) map[string]string {
	out := make(map[string]string, len(list))
	for k, v := range list {
		out[string(k)] = v.String()
	}
	return out
}

// secondsSince is never negative, so clock skew reads as "just now".
func secondsSince(t, now time.Time) int64 {
	if t.IsZero() || now.Before(t) {
		return 0
	}
	return int64(now.Sub(t).Seconds())
}

func int64Ptr(v int64) *int64 { return &v }

package kubernetes

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// Where a pod could run, and what keeps a node from being drained. The message
// of the scheduler only counts nodes per reason. It does not say that the one
// node that would fit is the cordoned one, so the nodes are compared here.

const (
	// nodeCap: a list that is not complete cannot prove that no node fits.
	nodeCap = 2000
	// maxNames bounds every list of names in an observation.
	maxNames = 5
)

type nodeList struct {
	items []corev1.Node
	ok    bool
	many  bool // too many to list
}

// allNodes lists the nodes once per collection. ok is false when they cannot be
// listed, or when there are too many to list.
func (c *run) allNodes(ctx context.Context) ([]corev1.Node, bool) {
	if c.nodes == nil {
		l := &nodeList{}
		list, err := collect.List(ctx, "nodes", func() (*corev1.NodeList, error) {
			return c.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: nodeCap})
		})
		c.unread(err, "nodes", "")
		if err == nil && list.Continue == "" {
			l.items, l.ok = slices.Clone(list.Items), true // the list can be shared
			sort.Slice(l.items, func(i, j int) bool { return l.items[i].Name < l.items[j].Name })
		}
		l.many = err == nil && list.Continue != ""
		c.nodes = l
	}
	return c.nodes.items, c.nodes.ok
}

// AllNodes lists the nodes for a scan, which shares the answer with its
// investigations. ok is false when they cannot be listed or are too many.
func AllNodes(ctx context.Context, client kubernetes.Interface) ([]corev1.Node, bool) {
	list, err := collect.List(ctx, "nodes", func() (*corev1.NodeList, error) {
		return client.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: nodeCap})
	})
	if err != nil || list.Continue != "" {
		return nil, false
	}
	return list.Items, true
}

// placementObservation compares a pod that has no node with every node. A
// candidate is a node with the right labels that is large enough.
func (c *run) placementObservation(ctx context.Context, pod *corev1.Pod, res model.ResourceRef) []model.Observation {
	if pod.Spec.NodeName != "" || pod.Status.Phase != corev1.PodPending || pod.DeletionTimestamp != nil {
		return nil
	}
	ref := model.SourceRef{System: "k8s", Query: "GET /api/v1/nodes"}
	emit := func(p map[string]any) []model.Observation {
		return []model.Observation{collect.NewObservation("scheduling.nodes", ref, pod.CreationTimestamp.Time, res, p, 1.0)}
	}
	if len(pod.Spec.SchedulingGates) > 0 {
		var gates []string
		for _, g := range pod.Spec.SchedulingGates {
			gates = append(gates, g.Name)
		}
		return emit(map[string]any{"gates": gates})
	}
	nodes, ok := c.allNodes(ctx)
	if !ok || len(nodes) == 0 {
		return nil
	}
	want := podRequests(pod)
	matching := 0
	var candidates []*corev1.Node
	largest := corev1.ResourceList{}
	offered := map[corev1.ResourceName]int{}
	for i := range nodes {
		n := &nodes[i]
		if !nodeSelected(pod, n) {
			continue
		}
		matching++
		fits := true
		for name, q := range want {
			have := n.Status.Allocatable[name]
			if !have.IsZero() {
				offered[name]++
			}
			if cur, seen := largest[name]; !seen || have.Cmp(cur) > 0 {
				largest[name] = have
			}
			fits = fits && q.Cmp(have) <= 0
		}
		if fits {
			candidates = append(candidates, n)
		}
	}
	payload := map[string]any{"nodes": len(nodes), "matching": matching, "candidates": len(candidates)}
	if s := selectorText(pod); s != "" {
		payload["selector"] = s
	}
	if matching > 0 && payload["selector"] != nil {
		c.volumeElsewhere(ctx, pod, nodes, payload)
	}
	var resources []map[string]any
	if matching > 0 {
		for name, q := range want {
			l := largest[name]
			resources = append(resources, map[string]any{"name": string(name), "request": q.String(), "largest": l.String(), "offered_by": offered[name], "too_large": q.Cmp(l) > 0})
		}
		sort.Slice(resources, func(i, j int) bool { return resources[i]["name"].(string) < resources[j]["name"].(string) })
		payload["resources"] = resources
	}
	var cordoned []string
	var open []*corev1.Node
	taints := map[string]int{}
	var gone []string
	var down []model.Observation
	for _, n := range candidates {
		if n.Spec.Unschedulable && !tolerates(pod, &corev1.Taint{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule}) {
			cordoned = append(cordoned, n.Name)
			continue
		}
		if t := untolerated(pod, n); t != "" {
			taints[t]++
			// The taint only stands for the state of the node. That state is the cause.
			if notReporting(t) {
				gone = append(gone, n.Name)
				down = append(down, nodeObservations(n, ref)...)
			}
			continue
		}
		open = append(open, n)
	}
	payload["open"], payload["cordoned"] = len(open), len(cordoned)
	if len(cordoned) > 0 {
		payload["cordoned_nodes"] = firstNames(cordoned)
	}
	if len(open) > 0 {
		down = nil // another node would do
	}
	if len(gone) > 0 {
		payload["down_nodes"] = firstNames(gone)
	}
	if len(taints) > 0 {
		var list []map[string]any
		for t, n := range taints {
			list = append(list, map[string]any{"taint": t, "nodes": n})
		}
		sort.Slice(list, func(i, j int) bool { return list[i]["taint"].(string) < list[j]["taint"].(string) })
		payload["untolerated"] = list
	}
	if h := c.holders(ctx, open, func(p *corev1.Pod) bool { return sharesDevice(want, podRequests(p)) }, hasDevice(want)); len(h) > 0 {
		payload["holders"] = h
	}
	if ports := hostPorts(pod); len(ports) > 0 {
		var names []string
		for p := range ports {
			names = append(names, p)
		}
		sort.Strings(names)
		payload["host_ports"] = names
		taken := map[string]bool{}
		if h := c.holders(ctx, open, func(p *corev1.Pod) bool {
			for port := range hostPorts(p) {
				if ports[port] {
					taken[port] = true
				}
			}
			return sharesPort(ports, hostPorts(p))
		}, true); len(h) > 0 {
			payload["port_holders"] = h
			names = nil
			for p := range taken {
				names = append(names, p)
			}
			sort.Strings(names)
			payload["taken_ports"] = names
		}
	}
	return append(emit(payload), down...)
}

var volumePlaceRE = regexp.MustCompile(`PersistentVolume's node affinity|volume node affinity conflict`)

// volumeElsewhere names a claim whose volume exists only on nodes that the pod does not
// ask for. The volumes are read when the scheduler speaks of them.
func (c *run) volumeElsewhere(ctx context.Context, pod *corev1.Pod, nodes []corev1.Node, payload map[string]any) {
	if !volumePlaceRE.MatchString(c.schedulerSays(ctx, pod)) {
		return
	}
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim == nil {
			continue
		}
		claim := v.PersistentVolumeClaim.ClaimName
		pvc, err := c.client.CoreV1().PersistentVolumeClaims(pod.Namespace).Get(ctx, claim, metav1.GetOptions{})
		if err != nil || pvc.Spec.VolumeName == "" {
			continue // pvcObservations notes a claim that cannot be read
		}
		pv, err := c.persistentVolume(ctx, pvc.Spec.VolumeName)
		if err != nil {
			c.unreadFor(err, "persistentvolumes", "", "on which nodes the volumes of the pod exist", "")
			return
		}
		if pv == nil || pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
			continue
		}
		var has []string
		both := false
		for i := range nodes {
			if termsMatch(pv.Spec.NodeAffinity.Required.NodeSelectorTerms, &nodes[i]) {
				has = append(has, nodes[i].Name)
				both = both || nodeSelected(pod, &nodes[i])
			}
		}
		if len(has) > 0 && !both {
			payload["claim"], payload["volume_nodes"], payload["volume_node_count"] = claim, firstNames(has), len(has)
			return
		}
	}
}

func (c *run) schedulerSays(ctx context.Context, pod *corev1.Pod) string {
	var out []string
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodScheduled {
			out = append(out, cond.Message)
		}
	}
	if len(out) == 0 {
		evs, _ := c.eventsFor(ctx, pod.Namespace, "Pod", pod.Name, api.Window{}) // a refused read is noted there
		for _, e := range evs {
			if m, _ := e.Payload["message"].(string); e.Payload["reason"] == "FailedScheduling" {
				out = append(out, m)
			}
		}
	}
	return strings.Join(out, "\n")
}

// persistentVolume reads one volume with list, which is the only right that rbac.yaml
// gives for volumes.
func (c *run) persistentVolume(ctx context.Context, name string) (*corev1.PersistentVolume, error) {
	list, err := c.client.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + name})
	if err != nil {
		return nil, err
	}
	for i := range list.Items {
		if list.Items[i].Name == name {
			return &list.Items[i], nil
		}
	}
	return nil, nil
}

func notReporting(taint string) bool {
	return strings.HasPrefix(taint, corev1.TaintNodeUnreachable) || strings.HasPrefix(taint, corev1.TaintNodeNotReady)
}

// extended reports a device such as nvidia.com/gpu, which a device plugin offers.
func extended(name corev1.ResourceName) bool {
	return strings.Contains(string(name), "/") && !strings.HasPrefix(string(name), "kubernetes.io/")
}

func hasDevice(l corev1.ResourceList) bool {
	for name := range l {
		if extended(name) {
			return true
		}
	}
	return false
}

func sharesDevice(a, b corev1.ResourceList) bool {
	for name := range a {
		if q, ok := b[name]; ok && extended(name) && !q.IsZero() {
			return true
		}
	}
	return false
}

func sharesPort(a, b map[string]bool) bool {
	for p := range a {
		if b[p] {
			return true
		}
	}
	return false
}

// hostPorts lists the ports a pod opens on its node, like "18080/TCP".
func hostPorts(pod *corev1.Pod) map[string]bool {
	out := map[string]bool{}
	for i := range pod.Spec.Containers {
		for _, p := range pod.Spec.Containers[i].Ports {
			if p.HostPort > 0 {
				proto := p.Protocol
				if proto == "" {
					proto = corev1.ProtocolTCP
				}
				out[fmt.Sprintf("%d/%s", p.HostPort, proto)] = true
			}
		}
	}
	return out
}

// holders names the pods on the given nodes that have what the pod needs. With
// more than a few nodes the names say little, so they are left out.
func (c *run) holders(ctx context.Context, nodes []*corev1.Node, has func(*corev1.Pod) bool, relevant bool) []string {
	if !relevant || len(nodes) > maxNames {
		return nil
	}
	var out []string
	for _, n := range nodes {
		pods, ok := c.nodePods[n.Name]
		if !ok {
			l, err := c.client.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + n.Name, Limit: podListCap})
			if err == nil {
				pods = l.Items
			}
			c.unreadFor(err, "pods", "", "which pods hold the device or port", "")
			c.nodePods[n.Name] = pods
		}
		for i := range pods {
			p := &pods[i]
			if p.Spec.NodeName == n.Name && p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed && has(p) {
				out = append(out, p.Namespace+"/"+p.Name)
			}
		}
	}
	sort.Strings(out)
	return firstNames(out)
}

func firstNames(l []string) []string {
	if len(l) > maxNames {
		return l[:maxNames]
	}
	return l
}

// podRequests is what the scheduler looks for: the sum of the containers, or
// the largest init container if that needs more.
func podRequests(pod *corev1.Pod) corev1.ResourceList {
	sum := corev1.ResourceList{}
	add := func(l corev1.ResourceList) {
		for name, q := range l {
			cur := sum[name]
			cur.Add(q)
			sum[name] = cur
		}
	}
	for i := range pod.Spec.Containers {
		add(requestsOf(&pod.Spec.Containers[i]))
	}
	for i := range pod.Spec.InitContainers {
		if r := pod.Spec.InitContainers[i].RestartPolicy; r != nil && *r == corev1.ContainerRestartPolicyAlways {
			add(requestsOf(&pod.Spec.InitContainers[i]))
		}
	}
	for i := range pod.Spec.InitContainers {
		for name, q := range requestsOf(&pod.Spec.InitContainers[i]) {
			if cur := sum[name]; q.Cmp(cur) > 0 {
				sum[name] = q
			}
		}
	}
	add(pod.Spec.Overhead)
	for name, q := range sum {
		if q.IsZero() {
			delete(sum, name)
		}
	}
	return sum
}

// requestsOf fills in the limit where no request is given, as the API server does.
func requestsOf(ctr *corev1.Container) corev1.ResourceList {
	out := corev1.ResourceList{}
	for name, q := range ctr.Resources.Limits {
		out[name] = q
	}
	for name, q := range ctr.Resources.Requests {
		out[name] = q
	}
	return out
}

// nodeSelected reports whether the labels of a node are the ones the pod asks for.
func nodeSelected(pod *corev1.Pod, n *corev1.Node) bool {
	if !labelsMatch(pod.Spec.NodeSelector, n.Labels) {
		return false
	}
	a := pod.Spec.Affinity
	if a == nil || a.NodeAffinity == nil || a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return true
	}
	return termsMatch(a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms, n)
}

// termsMatch reports a node that fits one of the terms, for a pod or for a volume.
func termsMatch(terms []corev1.NodeSelectorTerm, n *corev1.Node) bool {
	for _, term := range terms {
		if len(term.MatchExpressions)+len(term.MatchFields) > 0 &&
			expressionsMatch(term.MatchExpressions, n.Labels) && expressionsMatch(term.MatchFields, map[string]string{"metadata.name": n.Name}) {
			return true
		}
	}
	return false
}

var nodeOperators = map[corev1.NodeSelectorOperator]selection.Operator{
	corev1.NodeSelectorOpIn: selection.In, corev1.NodeSelectorOpNotIn: selection.NotIn, corev1.NodeSelectorOpExists: selection.Exists,
	corev1.NodeSelectorOpDoesNotExist: selection.DoesNotExist, corev1.NodeSelectorOpGt: selection.GreaterThan, corev1.NodeSelectorOpLt: selection.LessThan,
}

func expressionsMatch(list []corev1.NodeSelectorRequirement, have map[string]string) bool {
	for _, e := range list {
		r, err := labels.NewRequirement(e.Key, nodeOperators[e.Operator], e.Values)
		if err != nil || !r.Matches(labels.Set(have)) {
			return false
		}
	}
	return true
}

func selectorText(pod *corev1.Pod) string {
	var parts []string
	for k, v := range pod.Spec.NodeSelector {
		parts = append(parts, k+"="+v)
	}
	sort.Strings(parts)
	if a := pod.Spec.Affinity; a != nil && a.NodeAffinity != nil && a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution != nil {
		for _, term := range a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
			for _, e := range term.MatchExpressions {
				parts = append(parts, strings.TrimSpace(e.Key+" "+string(e.Operator)+" "+strings.Join(e.Values, ",")))
			}
		}
	}
	return strings.Join(parts, ", ")
}

// untolerated returns the first taint that keeps the pod off a node.
func untolerated(pod *corev1.Pod, n *corev1.Node) string {
	for i := range n.Spec.Taints {
		t := &n.Spec.Taints[i]
		if t.Effect == corev1.TaintEffectPreferNoSchedule || t.Key == corev1.TaintNodeUnschedulable {
			continue
		}
		if !tolerates(pod, t) {
			return t.ToString()
		}
	}
	return ""
}

func tolerates(pod *corev1.Pod, t *corev1.Taint) bool {
	for i := range pod.Spec.Tolerations {
		if pod.Spec.Tolerations[i].ToleratesTaint(klog.Background(), t, true) {
			return true
		}
	}
	return false
}

// budgetObservations reports the PodDisruptionBudgets that keep the pod on a node
// that was cordoned, so a drain of that node cannot finish. A budget without
// room is normal for one replica, and only matters then.
func (c *run) budgetObservations(ctx context.Context, pod *corev1.Pod) []model.Observation {
	if pod.Spec.NodeName == "" || pod.DeletionTimestamp != nil {
		return nil
	}
	l, ok := c.budgets[pod.Namespace]
	if !ok {
		list, err := collect.List(ctx, "poddisruptionbudgets/"+pod.Namespace, func() (*policyv1.PodDisruptionBudgetList, error) {
			return c.client.PolicyV1().PodDisruptionBudgets(pod.Namespace).List(ctx, metav1.ListOptions{})
		})
		if l.err = err; err == nil {
			l.items = list.Items
		}
		c.budgets[pod.Namespace] = l
	}
	if !c.cordoned(ctx, pod.Spec.NodeName) {
		return nil // a budget matters for nothing else
	}
	c.unread(l.err, "poddisruptionbudgets", pod.Namespace)
	ref := model.SourceRef{System: "k8s", Query: "list poddisruptionbudgets"}
	selecting := Selecting(l.items, pod)
	full, several := HoldBack(selecting, pod)
	if several {
		return []model.Observation{collect.NewObservation("pdb.overlap", ref, time.Time{}, WorkloadOf(pod), map[string]any{
			"node": pod.Spec.NodeName, "pod": pod.Name, "budgets": BudgetNames(selecting)}, 1.0)}
	}
	var out []model.Observation
	for _, b := range full {
		var its []*corev1.Pod
		shared := false
		if pods, err := c.listPods(ctx, pod.Namespace); err == nil && c.pods[pod.Namespace].next == "" {
			its, shared = selectedBy(b, l.items, pods)
		}
		count := CountBudget(b, its, shared, c.now)
		if count.Young {
			out = append(out, collect.NewObservation("pdb.uncounted", ref, count.Since, model.ResourceRef{Kind: "pdb", Namespace: b.Namespace, Name: b.Name},
				map[string]any{"node": pod.Spec.NodeName, "pod": pod.Name, "age_seconds": secondsSince(count.Since, c.now), "state": count.State}, 1.0))
			continue
		}
		rule := ""
		if v := b.Spec.MinAvailable; v != nil {
			rule = "minAvailable " + v.String()
		} else if v := b.Spec.MaxUnavailable; v != nil {
			rule = "maxUnavailable " + v.String()
		}
		out = append(out, collect.NewObservation("pdb.blocking", ref, b.CreationTimestamp.Time,
			model.ResourceRef{Kind: "pdb", Namespace: b.Namespace, Name: b.Name}, map[string]any{
				"node": pod.Spec.NodeName, "pod": pod.Name, "rule": rule,
				"healthy": count.Healthy, "desired_healthy": b.Status.DesiredHealthy, "expected": b.Status.ExpectedPods,
				"state": count.State, "message": count.Message,
			}, 1.0))
	}
	return out
}

// BudgetFull reports a budget that allows no eviction right now. It is worth a word
// only when it guards a pod: a budget without pods allows none either.
func BudgetFull(b *policyv1.PodDisruptionBudget) bool {
	return b.Status.DisruptionsAllowed <= 0 || b.Status.ObservedGeneration < b.Generation
}

// budgetGrace is far more than the disruption controller needs to count.
const budgetGrace = 2 * time.Minute

// BudgetYoung reports a budget that was made or changed at a moment that is not long
// ago, and whose status is still the one from before. It allows no eviction yet, and
// that says nothing about the next one.
func BudgetYoung(b *policyv1.PodDisruptionBudget, now time.Time) (at time.Time, young bool) {
	if b.Status.ObservedGeneration >= b.Generation {
		return at, false
	}
	if _, at = lastSetBy(b.ManagedFields, "f:spec"); at.IsZero() {
		at = b.CreationTimestamp.Time
	}
	return at, now.Sub(at) < budgetGrace
}

// Why a budget that guards a pod has no room.
const (
	BudgetCannotCount  = "cannot-count"  // the controller gave up, its message says why
	BudgetNotYet       = "not-yet"       // the controller has not counted the pods yet
	BudgetNoController = "no-controller" // it counts replicas, and its pods have no controller
	BudgetNever        = "never"         // it needs all of its pods
	BudgetBroken       = "broken"        // pods that are not healthy use it up
	BudgetUsed         = "used"          // evictions that go on use it up
	BudgetBehind       = "behind"        // its pods are ready, and the status does not know it
	BudgetShared       = "shared"        // the same, because another budget has some of its pods too
)

// BudgetState returns the reason, and the message of the controller if there is one.
func BudgetState(b *policyv1.PodDisruptionBudget) (state, message string) {
	s, byScale := b.Status, b.Spec.MinAvailable == nil || b.Spec.MinAvailable.Type == intstr.String
	for _, cond := range s.Conditions {
		if cond.Type == policyv1.DisruptionAllowedCondition && cond.Reason == policyv1.SyncFailedReason && cond.Status == metav1.ConditionFalse {
			return BudgetCannotCount, cond.Message
		}
	}
	switch {
	case s.ObservedGeneration < b.Generation, s.ExpectedPods <= 0 && !byScale:
		return BudgetNotYet, ""
	case s.ExpectedPods <= 0:
		return BudgetNoController, ""
	case s.DesiredHealthy >= s.ExpectedPods:
		return BudgetNever, ""
	case s.CurrentHealthy < s.ExpectedPods:
		return BudgetBroken, ""
	}
	return BudgetUsed, ""
}

// BudgetCount is why a budget has no room, after its status was held against its pods.
type BudgetCount struct {
	State, Message string
	Healthy        int32     // of the pods as they are now
	Since          time.Time // when the status fell behind
	Young          bool      // that is not long ago, so nobody is to blame yet
}

// CountBudget does not trust a status that its own pods contradict. pods are the ones
// that the budget selects, or none when they were not read. shared says that another
// budget selects some of them too: Kubernetes updates only one budget of a pod.
func CountBudget(b *policyv1.PodDisruptionBudget, pods []*corev1.Pod, shared bool, now time.Time) BudgetCount {
	c := BudgetCount{Healthy: b.Status.CurrentHealthy}
	c.State, c.Message = BudgetState(b)
	c.Since, c.Young = BudgetYoung(b, now)
	if len(pods) == 0 || c.Young || c.State != BudgetBroken && c.State != BudgetNotYet || b.Status.ObservedGeneration < b.Generation {
		return c
	}
	var made, ready time.Time // the newest of each
	c.Healthy = 0
	for _, p := range pods {
		if p.CreationTimestamp.After(made) {
			made = p.CreationTimestamp.Time
		}
		if at, ok := countsAsHealthy(b, p, now); ok {
			c.Healthy++
			if at.After(ready) {
				ready = at
			}
		}
	}
	switch {
	case c.State == BudgetNotYet:
		c.Since = made
	case c.Healthy <= b.Status.DesiredHealthy:
		return c
	case shared:
		c.State = BudgetShared
		return c
	default:
		c.State, c.Since = BudgetBehind, ready
	}
	c.Young = now.Sub(c.Since) < budgetGrace
	return c
}

// disruptedFor is how long Kubernetes leaves a pod out after its eviction was allowed.
const disruptedFor = 2 * time.Minute

// countsAsHealthy follows countHealthyPods of the disruption controller.
func countsAsHealthy(b *policyv1.PodDisruptionBudget, p *corev1.Pod, now time.Time) (since time.Time, ok bool) {
	if at, evicted := b.Status.DisruptedPods[p.Name]; p.DeletionTimestamp != nil || evicted && now.Sub(at.Time) < disruptedFor {
		return since, false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return c.LastTransitionTime.Time, true
		}
	}
	return since, false
}

// selectedBy are the pods of a budget, and whether another budget has one of them too.
func selectedBy(b *policyv1.PodDisruptionBudget, budgets []policyv1.PodDisruptionBudget, pods []corev1.Pod) (out []*corev1.Pod, shared bool) {
	for i := range pods {
		if !ended(&pods[i]) && budgetSelects(b, &pods[i]) {
			out = append(out, &pods[i])
			shared = shared || len(Selecting(budgets, &pods[i])) > 1
		}
	}
	return out, shared
}

// HoldBack says which of the budgets that select a pod keep a drain from evicting it.
// With several nothing else counts: the API refuses such a pod before it looks at the
// numbers. It follows the eviction API (pkg/registry/core/pod/storage/eviction.go).
func HoldBack(selecting []*policyv1.PodDisruptionBudget, pod *corev1.Pod) (full []*policyv1.PodDisruptionBudget, several bool) {
	if !AsksBudgets(pod) {
		return nil, false
	}
	for _, b := range selecting {
		if BudgetFull(b) && !GoesUnready(b, pod) {
			full = append(full, b)
		}
	}
	return full, len(selecting) > 1
}

// Selecting are the budgets of the namespace of a pod that select it.
func Selecting(budgets []policyv1.PodDisruptionBudget, pod *corev1.Pod) (out []*policyv1.PodDisruptionBudget) {
	for i := range budgets {
		if budgetSelects(&budgets[i], pod) {
			out = append(out, &budgets[i])
		}
	}
	return out
}

// BudgetNames are sorted, so that every pod of a workload gives the same text.
func BudgetNames(budgets []*policyv1.PodDisruptionBudget) (out []string) {
	for _, b := range budgets {
		out = append(out, b.Name)
	}
	sort.Strings(out)
	return out
}

// AsksBudgets reports whether a drain evicts the pod and the API looks at its budgets.
func AsksBudgets(pod *corev1.Pod) bool {
	if pod.Spec.NodeName == "" || pod.DeletionTimestamp != nil || ended(pod) || pod.Status.Phase == corev1.PodPending {
		return false
	}
	return !slices.ContainsFunc(pod.OwnerReferences, func(o metav1.OwnerReference) bool { return o.Kind == "DaemonSet" || o.Kind == "Node" })
}

// GoesUnready reports a pod that is not ready and that the budget lets go without
// counting it. With 0 healthy pods needed it does not, unless its policy says so.
func GoesUnready(b *policyv1.PodDisruptionBudget, pod *corev1.Pod) bool {
	if podReady(pod) {
		return false
	}
	policy := b.Spec.UnhealthyPodEvictionPolicy
	return policy != nil && *policy == policyv1.AlwaysAllow || b.Status.CurrentHealthy >= b.Status.DesiredHealthy && b.Status.DesiredHealthy > 0
}

func budgetSelects(b *policyv1.PodDisruptionBudget, pod *corev1.Pod) bool {
	s, err := metav1.LabelSelectorAsSelector(b.Spec.Selector)
	return err == nil && s.Matches(labels.Set(pod.Labels))
}

func (c *run) cordoned(ctx context.Context, name string) bool {
	if set, known := c.cordons[name]; known {
		return set
	}
	nodes, _ := c.allNodes(ctx)
	for i := range nodes {
		if nodes[i].Name == name {
			return nodes[i].Spec.Unschedulable
		}
	}
	if !c.nodes.many {
		return false
	}
	n, err := c.client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	c.unread(err, "nodes", "")
	c.cordons[name] = err == nil && n.Spec.Unschedulable
	return c.cordons[name]
}

// Drain is a pod that a cordoned node cannot get rid of now.
type Drain struct {
	Pod    *corev1.Pod
	Budget string    // the only one, or "" when the pod has several
	Young  time.Time // set when it is too early to say, because the budget changed then
	Ready  bool      // it was not the budget that changed then, its pods became ready
}

// DrainBlocked returns a pod on a cordoned node for each budget that holds one there
// because it has no room, and for each workload whose pods have several budgets.
// missed names what could not be read, so that nobody takes an empty answer for a free
// way.
func DrainBlocked(ctx context.Context, client kubernetes.Interface, budgets []policyv1.PodDisruptionBudget, now time.Time) (out []Drain, missed []string) {
	in := map[string][]policyv1.PodDisruptionBudget{}
	for _, b := range budgets {
		in[b.Namespace] = append(in[b.Namespace], b)
	}
	maps.DeleteFunc(in, func(_ string, l []policyv1.PodDisruptionBudget) bool { return len(l) == 1 && !BudgetFull(&l[0]) })
	if len(in) == 0 {
		return nil, nil
	}
	c := New(client).newRun(time.Time{})
	nodes, ok := c.allNodes(ctx)
	if !ok {
		return nil, []string{"nodes"}
	}
	if !slices.ContainsFunc(nodes, func(n corev1.Node) bool { return n.Spec.Unschedulable }) {
		return nil, nil
	}
	for _, ns := range slices.Sorted(maps.Keys(in)) {
		pods, err := c.allPods(ctx, ns)
		if err != nil {
			missed = append(missed, "pods in "+ns)
		}
		whole := pods
		if err != nil {
			whole = nil
		}
		seen := map[model.ResourceRef]bool{}
		for i := range pods {
			p := &pods[i]
			if !c.cordoned(ctx, p.Spec.NodeName) {
				continue
			}
			for _, d := range drains(in[ns], p, whole, now) {
				by := model.ResourceRef{Kind: "pdb", Name: d.Budget}
				if d.Budget == "" {
					by = WorkloadOf(p)
				}
				if !seen[by] {
					seen[by] = true
					out = append(out, d)
				}
			}
		}
	}
	return out, missed
}

// drains needs all pods of the namespace to check the numbers of a budget.
func drains(budgets []policyv1.PodDisruptionBudget, pod *corev1.Pod, pods []corev1.Pod, now time.Time) (out []Drain) {
	full, several := HoldBack(Selecting(budgets, pod), pod)
	if several {
		return []Drain{{Pod: pod}}
	}
	for _, b := range full {
		d := Drain{Pod: pod, Budget: b.Name}
		its, shared := selectedBy(b, budgets, pods)
		if n := CountBudget(b, its, shared, now); n.Young {
			d.Young, d.Ready = n.Since, n.State == BudgetBehind
		}
		out = append(out, d)
	}
	return out
}

// allPods is listPods without its limit.
func (c *run) allPods(ctx context.Context, ns string) ([]corev1.Pod, error) {
	pods, err := c.listPods(ctx, ns)
	l := c.pods[ns]
	for err == nil && l.next != "" {
		var more *corev1.PodList
		if more, err = c.client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{Limit: podListCap, Continue: l.next}); err == nil {
			l.items, l.next = append(l.items, more.Items...), more.Continue
			c.pods[ns] = l
			pods = l.items
		}
	}
	return pods, err
}

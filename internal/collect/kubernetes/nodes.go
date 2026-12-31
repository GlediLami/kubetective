package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// A node as the target of an investigation. Everything here comes from the API
// server. The log of the kubelet and the host itself are out of reach, and the
// proxy of the kubelet stays closed: nodes/proxy allows far more than reading.

const (
	// nodeEvents is where the kubelet writes events about its node.
	nodeEvents = "default"
	leases     = "kube-node-lease"
	// detachGrace is how long the attach controller itself waits for an unmount.
	detachGrace = 6 * time.Minute
	// attachmentCap: a list that is not complete gives a wrong count.
	attachmentCap = 5000
	// maxNamespaces bounds how many namespaces one node makes us list.
	maxNamespaces = 20
)

var namespacesRead = fmt.Sprintf("only %d namespaces of a node are read", maxNamespaces)

// compareTimeout is for the lists of other namespaces, all together. They only add to
// the answer, and an API server that hangs would hold it up for each of them.
var compareTimeout = 90 * time.Second

func (c *run) collectNode(ctx context.Context, scope *collect.ScopePlan, name string) ([]model.Observation, []model.SourceRef, error) {
	node, err := c.client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		c.unread(err, "nodes", "")
		return nil, nil, fmt.Errorf("get node %s: %w", name, err)
	}
	refs := []model.SourceRef{{System: "k8s", Query: "GET /api/v1/nodes/" + name}}
	res := model.ResourceRef{Kind: "node", Name: name}
	c.cordons[name] = node.Spec.Unschedulable
	pods, podsKnown := c.podsOn(ctx, name)
	obs := nodeObservations(node, refs[0])
	state := c.nodeState(ctx, node, pods, podsKnown, scope.Window.Start)
	volumes, detaching := c.volumesOf(ctx, node, res)
	if len(detaching) > 0 {
		state["detaching"] = detaching
	}
	obs = append(obs, collect.NewObservation("node.state", refs[0], node.CreationTimestamp.Time, res, state, 1.0))
	evs, _ := c.eventsFor(ctx, nodeEvents, "Node", name, scope.Window)
	for _, e := range evs { // a node is in no namespace, its events are
		obs = append(obs, collect.NewObservation(e.Kind, e.Source, e.Timestamp, res, e.Payload, 1.0))
	}
	obs = append(obs, volumes...)
	ctx, cancel := context.WithTimeout(ctx, compareTimeout)
	defer cancel()
	if o, ok := c.failingHere(ctx, node, pods, res); ok {
		obs = append(obs, o)
	}
	if node.Spec.Unschedulable {
		obs = append(obs, c.drainOf(ctx, pods)...)
	}
	return obs, refs, nil
}

// podsOn lists the pods of a node that have not ended.
func (c *run) podsOn(ctx context.Context, node string) (out []*corev1.Pod, known bool) {
	l, err := c.client.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + node, Limit: podListCap})
	c.unreadFor(err, "pods", "", "what runs on the node", "")
	if err != nil {
		return nil, false
	}
	for i := range l.Items {
		if p := &l.Items[i]; p.Spec.NodeName == node && !ended(p) {
			out = append(out, p)
		}
	}
	return out, l.Continue == ""
}

func ended(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

func (c *run) nodeState(ctx context.Context, n *corev1.Node, pods []*corev1.Pod, podsKnown bool, since time.Time) map[string]any {
	info := n.Status.NodeInfo
	p := map[string]any{"kubelet_version": info.KubeletVersion, "runtime_version": info.ContainerRuntimeVersion, "cordoned": n.Spec.Unschedulable}
	v, err := c.client.Discovery().ServerVersion()
	c.unreadFor(err, "the version of the API server", "", "whether the kubelet fits to it", "")
	if err == nil {
		p["server_version"] = v.GitVersion
	}
	if n.Labels["type"] == "virtual-kubelet" {
		p["virtual"] = true
	}
	if young := c.youngPods(n, pods); len(young) > 0 {
		p["young_pods"] = young
		if at, ok := c.justReady(n); ok {
			p["ready_seconds"] = secondsSince(at, c.now)
		}
	}
	c.recordRestart(n, pods, since, p)
	if n.Spec.Unschedulable {
		if by, at := lastSetBy(n.ManagedFields, "f:spec", "f:unschedulable"); by != "" {
			p["cordoned_by"], p["cordoned_seconds"] = by, secondsSince(at, c.now)
		}
	}
	taints := []map[string]any{}
	for i := range n.Spec.Taints {
		t := &n.Spec.Taints[i]
		one := map[string]any{"taint_key": t.Key, "node_taint": t.ToString(), "effect": string(t.Effect)}
		if t.TimeAdded != nil {
			one["age_seconds"] = secondsSince(t.TimeAdded.Time, c.now)
		}
		taints = append(taints, one)
	}
	p["taints"] = taints
	p["resources"] = nodeResources(n, pods, podsKnown)
	if podsKnown {
		p["pods"], p["max_pods"] = int64(len(pods)), n.Status.Allocatable.Pods().Value()
	}
	lease, err := c.client.CoordinationV1().Leases(leases).Get(ctx, n.Name, metav1.GetOptions{})
	c.unread(err, "leases", "")
	if err == nil && lease.Spec.RenewTime != nil {
		p["lease_age_seconds"] = secondsSince(lease.Spec.RenewTime.Time, c.now)
	} else if apierrors.IsNotFound(err) {
		p["lease_missing"] = true
	}
	return p
}

// recordRestart says that the node went down and came back since then.
func (c *run) recordRestart(n *corev1.Node, pods []*corev1.Pod, since time.Time, p map[string]any) {
	var lost []LostPod
	for _, pod := range pods {
		if l, ok := LostOf(pod, since); ok {
			lost = append(lost, l)
		}
	}
	at, ready, ok := NodeRestart(n, lost)
	if !ok {
		return
	}
	p["restarted_pods"], p["restarted_seconds"], p["restarted_at"] = int64(len(lost)), secondsSince(at, c.now), at.UTC().Format(time.RFC3339)
	if !ready.IsZero() {
		p["restarted_ready_at"] = ready.UTC().Format(time.RFC3339)
	}
}

// youngPods are the ones that failingHere leaves out.
func (c *run) youngPods(n *corev1.Node, pods []*corev1.Pod) (out []string) {
	_, back := c.justReady(n)
	for _, p := range pods {
		if PodProblem(p) != "" && (back || c.starting(p)) {
			out = append(out, p.Namespace+"/"+p.Name)
		}
	}
	return out
}

// justReady reports a node that became ready so short a time ago that its pods can still
// be down because of the time before. How old they are says nothing then.
func (c *run) justReady(n *corev1.Node) (at time.Time, ok bool) {
	for _, cond := range n.Status.Conditions {
		if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
			at = cond.LastTransitionTime.Time
		}
	}
	return at, !at.IsZero() && c.now.Sub(at) < NodeSettles
}

// starting reports a pod that is no fault yet: it was just made, or its own probes give
// it more time.
func (c *run) starting(p *corev1.Pod) bool {
	return c.now.Sub(p.CreationTimestamp.Time) < analyze.StartupGrace*time.Second || StillStarting(p, c.now)
}

// nodeResources compares what the node has, what it offers and what its pods ask
// for: CPU, memory, and every device.
func nodeResources(n *corev1.Node, pods []*corev1.Pod, podsKnown bool) []map[string]any {
	asked := corev1.ResourceList{}
	for _, pod := range pods {
		for name, q := range podRequests(pod) {
			sum := asked[name]
			sum.Add(q)
			asked[name] = sum
		}
	}
	var names []string
	for name := range n.Status.Capacity {
		if name == corev1.ResourceCPU || name == corev1.ResourceMemory || extended(name) {
			names = append(names, string(name))
		}
	}
	// A device that is gone from the list shows only in what the pods ask for.
	for name := range asked {
		if _, listed := n.Status.Capacity[name]; extended(name) && !listed {
			names = append(names, string(name))
		}
	}
	sort.Strings(names)
	out := []map[string]any{}
	for _, s := range names {
		name := corev1.ResourceName(s)
		has, listed := n.Status.Capacity[name]
		offers, want := n.Status.Allocatable[name], asked[name]
		r := map[string]any{"name": s, "capacity": has.String(), "allocatable": offers.String(), "less": extended(name) && offers.Cmp(has) < 0}
		if extended(name) && has.IsZero() && !want.IsZero() {
			r["gone"], r["listed"] = true, listed
		}
		if podsKnown || r["gone"] == true { // some of the pods are enough to say that
			r["requested"] = want.String()
			r["percent"] = percentOf(want, offers)
		}
		out = append(out, r)
	}
	return out
}

func percentOf(part, whole resource.Quantity) int64 {
	if whole.IsZero() {
		return 0
	}
	return int64(100 * part.AsApproximateFloat64() / whole.AsApproximateFloat64())
}

// lastSetBy names the client that last wrote a field, and when. The API server
// notes that for every object.
func lastSetBy(fields []metav1.ManagedFieldsEntry, path ...string) (manager string, at time.Time) {
	for _, f := range fields {
		if f.FieldsV1 == nil || f.Time == nil || f.Time.Time.Before(at) {
			continue
		}
		var tree map[string]any
		if json.Unmarshal(f.FieldsV1.GetRawBytes(), &tree) != nil {
			continue
		}
		found := true
		for _, k := range path {
			next, ok := tree[k].(map[string]any)
			if found = ok; !ok {
				break
			}
			tree = next
		}
		if found {
			manager, at = f.Manager, f.Time.Time
		}
	}
	return manager, at
}

// volumesOf reports the volumes that do not get to the node or away from it, and
// how many of them each driver still allows. detaching has the ones that are on
// their way, and not for long enough to be a problem.
func (c *run) volumesOf(ctx context.Context, n *corev1.Node, res model.ResourceRef) (out []model.Observation, detaching []string) {
	list, err := c.client.StorageV1().VolumeAttachments().List(ctx, metav1.ListOptions{Limit: attachmentCap})
	c.unread(err, "volumeattachments", "")
	if err != nil {
		return nil, nil
	}
	if list.Continue != "" {
		c.capped("volumeattachments", "more volumes that do not get to the node or away from it", fmt.Sprintf("only the first %d are read", attachmentCap))
	}
	ref := model.SourceRef{System: "k8s", Query: "list volumeattachments"}
	perDriver := map[string]int64{}
	for i := range list.Items {
		a := &list.Items[i]
		if a.Spec.NodeName != n.Name {
			continue
		}
		perDriver[a.Spec.Attacher]++
		if p, at := attachmentProblem(a, c.now); p != nil {
			out = append(out, collect.NewObservation("volume.attachment", ref, at, res, p, 1.0))
		} else if v := a.Spec.Source.PersistentVolumeName; a.DeletionTimestamp != nil && v != nil {
			detaching = append(detaching, *v)
		}
	}
	csi, err := c.client.StorageV1().CSINodes().Get(ctx, n.Name, metav1.GetOptions{})
	c.unread(err, "csinodes", "")
	if err != nil || list.Continue != "" {
		return out, detaching
	}
	for _, d := range csi.Spec.Drivers {
		if d.Allocatable == nil || d.Allocatable.Count == nil {
			continue
		}
		out = append(out, collect.NewObservation("node.volumes", model.SourceRef{System: "k8s", Query: "GET csinodes/" + n.Name}, time.Time{}, res,
			map[string]any{"driver": d.Name, "limit": int64(*d.Allocatable.Count), "attached": perDriver[d.Name]}, 1.0))
	}
	return out, detaching
}

func attachmentProblem(a *storagev1.VolumeAttachment, now time.Time) (map[string]any, time.Time) {
	p := map[string]any{"driver": a.Spec.Attacher, "attached": a.Status.Attached}
	if v := a.Spec.Source.PersistentVolumeName; v != nil {
		p["volume_name"] = *v
	}
	at := a.CreationTimestamp.Time
	switch e, d := a.Status.AttachError, a.Status.DetachError; {
	case a.DeletionTimestamp != nil && (d != nil || now.Sub(a.DeletionTimestamp.Time) > detachGrace):
		p["problem"], p["age_seconds"] = "detach", secondsSince(a.DeletionTimestamp.Time, now)
		at = a.DeletionTimestamp.Time
		if d != nil {
			p["message"] = d.Message
		}
	case e != nil && !a.Status.Attached && a.DeletionTimestamp == nil:
		p["problem"], p["age_seconds"], p["message"] = "attach", secondsSince(at, now), e.Message
		at = e.Time.Time
	default:
		return nil, at
	}
	return p, at
}

// failingHere compares the pods that fail on this node with the pods of the same
// version on other nodes. Another version can fail for its own reason.
func (c *run) failingHere(ctx context.Context, n *corev1.Node, pods []*corev1.Pod, res model.ResourceRef) (model.Observation, bool) {
	var failing []map[string]any
	namespaces := map[string]bool{}
	seen := map[model.ResourceRef]bool{}
	if _, back := c.justReady(n); back {
		return model.Observation{}, false
	}
	for _, p := range pods {
		reason := PodProblem(p)
		at := WorkloadOf(p)
		if reason == "" || seen[at] || c.starting(p) {
			continue
		}
		if namespaces[p.Namespace] = true; len(namespaces) > maxNamespaces {
			c.capped("pods of other namespaces", "whether they fail only on this node", namespacesRead)
			break
		}
		seen[at] = true
		one := map[string]any{"pod": p.Name, "in_namespace": p.Namespace, "reason": reason, "kind": at.Kind, "workload": at.Name}
		all, err := c.podsInNamespace(ctx, p.Namespace)
		if err == nil {
			ok, bad := c.elsewhere(all, p, at, n.Name)
			one["ok_elsewhere"], one["failing_elsewhere"], one["fails_by_itself"] = ok, bad, c.losesPods(ctx, all, p, at)
		}
		failing = append(failing, one)
	}
	if len(failing) == 0 {
		return model.Observation{}, false
	}
	return collect.NewObservation("node.pods", model.SourceRef{System: "k8s", Query: "list pods (spec.nodeName=" + n.Name + ")"}, time.Time{}, res,
		map[string]any{"failing": failing}, 1.0), true
}

// losesPods reports a workload that ends its own pods, on whatever node they are.
func (c *run) losesPods(ctx context.Context, all []corev1.Pod, p *corev1.Pod, at model.ResourceRef) bool {
	owner := metav1.GetControllerOf(p)
	if owner != nil && (owner.Kind == "StatefulSet" || owner.Kind == "DaemonSet") {
		if _, err := c.eventsFor(ctx, p.Namespace, owner.Kind, owner.Name, api.Window{}); err != nil {
			return false
		}
		o := c.lostPods(ctx, owner.Kind, p.Namespace, owner.Name, owner.UID)
		if o == nil {
			return false
		}
		l, _ := analyze.LostPods(*o)
		msg, _ := o.Payload["message"].(string)
		return l.N > 0 && analyze.OwnEviction(ReasonEvicted, msg)
	}
	var fails []analyze.Fail
	var tries analyze.Tries
	for i := range all {
		if WorkloadOf(&all[i]) != at || RevisionHash(&all[i]) != RevisionHash(p) {
			continue
		}
		o := c.asEvicted(ctx, &all[i])
		age, end := c.now.Sub(o.CreationTimestamp.Time), c.now.Sub(FailedAt(o))
		switch {
		case o.Status.Phase == corev1.PodSucceeded:
			tries.Succeeded = append(tries.Succeeded, end)
		case CanRepeat(o) && (!EndedByNode(o) || analyze.OwnEviction(o.Status.Reason, o.Status.Message)):
			fails = append(fails, analyze.Fail{Born: age, Stopped: c.now.Sub(StoppedAt(o)), Ago: end})
			tries.Failed = append(tries.Failed, analyze.Try{Ago: end, Ran: age - end})
		}
	}
	if owner != nil && owner.Kind == "Job" {
		return len(tries.Failed) > 0 && tries.InVain()
	}
	_, yes := analyze.KeepsFailing(fails)
	return yes
}

func (c *run) elsewhere(all []corev1.Pod, p *corev1.Pod, at model.ResourceRef, node string) (ok, bad int64) {
	hash := RevisionHash(p)
	for i := range all {
		o := &all[i]
		if o.Spec.NodeName == "" || o.Spec.NodeName == node || ended(o) || o.DeletionTimestamp != nil || WorkloadOf(o) != at || RevisionHash(o) != hash {
			continue
		}
		if PodProblem(o) != "" {
			if !StillStarting(o, c.now) {
				bad++
			}
		} else if podReady(o) {
			ok++
		}
	}
	return ok, bad
}

// drainOf reports the budgets that keep pods on a cordoned node, one fact each.
func (c *run) drainOf(ctx context.Context, pods []*corev1.Pod) []model.Observation {
	var out []model.Observation
	seen := map[model.ResourceRef]bool{}
	namespaces := map[string]bool{}
	for _, p := range pods {
		if namespaces[p.Namespace] = true; len(namespaces) > maxNamespaces {
			c.capped("poddisruptionbudgets of other namespaces", "budgets there that hold up the drain", namespacesRead)
			break
		}
		for _, o := range c.budgetObservations(ctx, p) {
			if !seen[o.Resource] {
				seen[o.Resource] = true
				out = append(out, o)
			}
		}
	}
	return out
}

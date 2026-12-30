package upgrade

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/analyze/nodeunusable"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
)

const (
	longGrace     = 10 * time.Minute
	veryLongGrace = time.Hour
	// jobFinalizer is on every pod of a Job, and the Job controller removes it.
	jobFinalizer = "batch.kubernetes.io/job-tracking"
)

var (
	platform = &model.Who{Side: model.SidePlatform, Reason: "This is about the node and not about a workload."}
	setup    = &model.Who{Side: model.SideSetup, Reason: "A webhook is a rule of the cluster. Whoever runs it has to act."}
)

// owner blames the owner of a workload only outside of the namespaces of
// Kubernetes itself.
func owner(ref model.ResourceRef, reason string) *model.Who {
	if strings.HasPrefix(ref.Namespace, "kube-") {
		return unclear("It is in a namespace of Kubernetes. The platform or an add-on can own it.")
	}
	return &model.Who{Side: model.SideWorkload, Reason: reason}
}

func unclear(reason string) *model.Who { return &model.Who{Side: model.SideUnclear, Reason: reason} }

var nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

// kubectl returns a command only for names that can be pasted into a shell.
func kubectl(format string, names ...string) string {
	args := make([]any, len(names))
	for i, n := range names {
		if !nameRE.MatchString(n) {
			return ""
		}
		args[i] = n
	}
	return "kubectl " + fmt.Sprintf(format, args...)
}

func (c *check) checkNodes(ctx context.Context) {
	for _, n := range c.targets {
		ref := model.ResourceRef{Kind: "node", Name: n.Name}
		look := kubectl("get node %s", n.Name)
		if s := readiness(n); s != corev1.ConditionTrue && len(c.moved(n.Name)) > 0 {
			f := Finding{Kind: "node-not-ready", Level: Hurts, Target: ref, Text: "Node " + n.Name + " is not ready, so a drain of it may not finish",
				Who: platform, Next: "repair the node first: kubetective investigate node/" + n.Name, Check: look}
			if s == corev1.ConditionUnknown {
				f.Level, f.Text = Blocks, "Node "+n.Name+" does not answer. The drain waits, because nobody confirms that its pods ended"
			}
			c.add(f, n.Name, nil)
		}
		if n.Spec.Unschedulable {
			c.add(Finding{Kind: "node-cordoned", Level: Note, Target: ref, Text: "Node " + n.Name + " is cordoned already, so pods of other nodes cannot move to it",
				Who: platform, Next: "find out why, before you count on its room", Check: look}, n.Name, nil)
		}
		c.checkSkew(n, ref, look)
	}
	c.checkAttachments(ctx)
}

func readiness(n *corev1.Node) corev1.ConditionStatus {
	for _, cond := range n.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			return cond.Status
		}
	}
	return corev1.ConditionUnknown
}

// checkSkew compares the kubelet with the API server after its upgrade, which
// comes first.
func (c *check) checkSkew(n *corev1.Node, ref model.ResourceRef, look string) {
	v := n.Status.NodeInfo.KubeletVersion
	k, ok := nodeunusable.Minor(v)
	if !ok || c.to == 0 || c.to-k <= nodeunusable.Behind(k) {
		return
	}
	c.add(Finding{Kind: "kubelet-too-old", Level: Hurts, Target: ref, Who: platform,
		Text: fmt.Sprintf("Node %s runs kubelet %s. An API server 1.%d supports kubelets that are at most %d minor versions older", n.Name, v, c.to, nodeunusable.Behind(k)),
		Next: "upgrade this node before the control plane", Check: look}, n.Name, nil)
}

func (c *check) targeted(node string) bool { return slices.Contains(c.res.Nodes, node) }

func (c *check) checkAttachments(ctx context.Context) {
	list, err := k8scollect.Attachments(ctx, c.client, c.Now)
	c.gap("volumeattachments", "volumes that do not detach from a node", Hurts, err)
	move := map[string]int{}
	for _, a := range list {
		if !c.targeted(a.Node) {
			continue
		}
		ref := model.ResourceRef{Kind: "node", Name: a.Node}
		if a.Problem == "" {
			move[a.Node]++
			continue
		}
		verb := "detach from"
		if a.Problem == "attach" {
			verb = "attach to"
		}
		text := fmt.Sprintf("Volume %s does not %s node %s since %s", a.Volume, verb, a.Node, analyze.Span(int64(a.Age.Seconds())))
		if a.Message != "" {
			text += ": " + strings.TrimRight(redact.Scrub(a.Message), ". \n")
		}
		c.add(Finding{Kind: "volume-stuck", Level: Hurts, Target: model.ResourceRef{Kind: "pv", Name: a.Volume}, Text: text + ". A pod that needs it cannot start on another node",
			Who: unclear("The driver, the storage system or the node can be the reason."), Next: "repair this first: kubetective investigate " + ref.String(), Check: kubectl("get volumeattachments")}, a.Node, nil)
	}
	for node, n := range move {
		c.add(Finding{Kind: "volumes-move", Level: Note, Target: model.ResourceRef{Kind: "node", Name: node}, Who: platform,
			Text: fmt.Sprintf("%d volume(s) of node %s have to detach and attach again, so the pods that use them start later", n, node),
			Next: "plan time for it", Check: kubectl("get volumeattachments")}, node, nil)
	}
}

func (c *check) checkPods() {
	live := map[string][]*corev1.Pod{}
	for _, p := range c.all {
		if p.DeletionTimestamp == nil {
			w := k8scollect.WorkloadOf(p).String()
			live[w] = append(live[w], p)
		}
	}
	for _, n := range c.targets {
		for _, p := range c.moved(n.Name) {
			w := k8scollect.WorkloadOf(p)
			if p.DeletionTimestamp != nil {
				c.leaving(p, n.Name)
				continue
			}
			if metav1.GetControllerOf(p) == nil {
				c.add(Finding{Kind: "no-controller", Level: Hurts, Target: w, Who: owner(w, "Only the owner of the pod can start it again."),
					Text: "Pod " + p.Name + " has no controller, so nothing makes it again. kubectl drain stops at it, and with --force it is lost",
					Next: "make it a Deployment, or note how to start it again", Check: kubectl("get pod %s -n %s", p.Name, p.Namespace)}, n.Name, p)
			} else if len(live[w.String()]) == 1 && w.Kind != "job" && w.Kind != "cronjob" && !c.budgeted(p) {
				c.add(Finding{Kind: "single-replica", Level: Note, Target: w, Who: owner(w, "The owner decides whether a short downtime is fine."),
					Text: w.String() + " runs one pod and has no budget, so it is down until the new pod is ready",
					Next: "run a second replica, if a downtime is not fine"}, n.Name, p)
			}
			c.checkGrace(p, w, n.Name)
			c.checkStorage(p, w, n.Name)
			for _, f := range p.Finalizers {
				if f != jobFinalizer {
					c.add(Finding{Kind: "pod-finalizer", Level: Note, Target: w, Who: unclear("The controller behind the finalizer has to remove it."),
						Text: fmt.Sprintf("Pods of %s have the finalizer %s, so the drain waits until its controller removes it", w, f),
						Next: "make sure that this controller runs during the upgrade"}, n.Name, p)
				}
			}
		}
	}
}

// leaving handles a pod that is being deleted already.
func (c *check) leaving(p *corev1.Pod, node string) {
	if !k8scollect.Overdue(p.DeletionTimestamp, c.Now) {
		return
	}
	ref := model.ResourceRef{Kind: "pod", Namespace: p.Namespace, Name: p.Name}
	text := fmt.Sprintf("Pod %s should be gone since %s, and the drain waits for it", p.Name, analyze.Span(int64(c.Now.Sub(p.DeletionTimestamp.Time).Seconds())))
	if len(p.Finalizers) > 0 {
		text += ". It has the finalizers " + strings.Join(p.Finalizers, ", ")
	}
	c.add(Finding{Kind: "pod-does-not-end", Level: Blocks, Target: ref, Text: text, Who: unclear("A finalizer, a volume or the node can hold the pod."),
		Next: "find out what holds it: kubetective investigate pod/" + p.Name + " -n " + p.Namespace, Check: kubectl("get pod %s -n %s", p.Name, p.Namespace)}, node, p)
}

func (c *check) budgeted(p *corev1.Pod) bool {
	return slices.ContainsFunc(c.budgets, func(b *policyv1.PodDisruptionBudget) bool { return b.Namespace == p.Namespace && selects(b, p) })
}

func selects(b *policyv1.PodDisruptionBudget, p *corev1.Pod) bool {
	s, err := metav1.LabelSelectorAsSelector(b.Spec.Selector)
	return err == nil && s.Matches(labels.Set(p.Labels))
}

func (c *check) checkGrace(p *corev1.Pod, w model.ResourceRef, node string) {
	s := p.Spec.TerminationGracePeriodSeconds
	if s == nil || time.Duration(*s)*time.Second < longGrace {
		return
	}
	f := Finding{Kind: "long-termination", Level: Note, Target: w, Who: owner(w, "The owner sets terminationGracePeriodSeconds."),
		Text: fmt.Sprintf("A pod of %s may take %s to end (terminationGracePeriodSeconds)", w, analyze.Span(*s)),
		Next: "plan time for it, and check how long your provider waits for a drain"}
	if time.Duration(*s)*time.Second >= veryLongGrace {
		f.Level = Hurts
		f.Text += ". Many upgrades do not wait that long and end the pod earlier"
	}
	c.add(f, node, p)
}

func (c *check) checkStorage(p *corev1.Pod, w model.ResourceRef, node string) {
	for i := range p.Spec.Volumes {
		v := &p.Spec.Volumes[i]
		switch {
		case v.EmptyDir != nil:
			c.add(Finding{Kind: "empty-dir", Level: Note, Target: w, Who: owner(w, "Only the owner knows whether the data matters."),
				Text: fmt.Sprintf("Pods of %s have an emptyDir, and its content is lost with the pod. kubectl drain needs --delete-emptydir-data", w),
				Next: "check that nothing in it is needed later"}, node, p)
		case v.HostPath != nil:
			c.hostPath(p, w, node, v)
		}
		if pv := c.volumeOf(p, v); pv != nil && local(pv) {
			c.add(Finding{Kind: "local-volume", Level: Hurts, Target: w, Who: unclear("It depends on whether the upgrade keeps the disk of the node."),
				Text: fmt.Sprintf("%s keeps data in volume %s, which exists on node %s only. It is down until the node is back, and the data is lost if the node is replaced", w, pv.Name, node),
				Next: "check that the upgrade keeps the disk of the node. If it does not, copy the data first", Check: kubectl("get pv %s", pv.Name)}, node, p)
		}
	}
}

func local(pv *corev1.PersistentVolume) bool { return pv.Spec.Local != nil || pv.Spec.HostPath != nil }

func (c *check) volumeOf(p *corev1.Pod, v *corev1.Volume) *corev1.PersistentVolume {
	switch {
	case v.PersistentVolumeClaim != nil:
		return c.volumes[p.Namespace+"/"+v.PersistentVolumeClaim.ClaimName]
	case v.Ephemeral != nil:
		return c.volumes[p.Namespace+"/"+p.Name+"-"+v.Name]
	}
	return nil
}

// hostPath matters when the pod can write to it. A socket holds no data.
func (c *check) hostPath(p *corev1.Pod, w model.ResourceRef, node string, v *corev1.Volume) {
	if t := v.HostPath.Type; t != nil && *t == corev1.HostPathSocket || strings.HasSuffix(v.HostPath.Path, ".sock") {
		return
	}
	writes := false
	for _, ctr := range slices.Concat(p.Spec.InitContainers, p.Spec.Containers) {
		for _, m := range ctr.VolumeMounts {
			writes = writes || m.Name == v.Name && !m.ReadOnly
		}
	}
	f := Finding{Kind: "host-path", Level: Hurts, Target: w, Who: owner(w, "The owner chose a directory of the node."),
		Text: fmt.Sprintf("%s can write to the directory %s of its node. What it wrote does not move with the pod", w, v.HostPath.Path),
		Next: "check that nothing in it is needed, or move it to a PersistentVolumeClaim"}
	if !writes {
		f.Kind, f.Level = "host-path-read", Note
		f.Text = fmt.Sprintf("%s reads %s of its node, so it needs the same files on the next one", w, v.HostPath.Path)
		f.Next = "check that the other nodes have them"
	}
	c.add(f, node, p)
}

// checkBudgets reads what the budgets say about the pods that have to move.
func (c *check) checkBudgets() {
	for _, n := range c.targets {
		for _, p := range c.moved(n.Name) {
			var holding []string
			for _, b := range c.budgets {
				if b.Namespace != p.Namespace || !k8scollect.BudgetHolds(b, p) {
					continue
				}
				holding = append(holding, b.Name)
				if f, ok := full(b); ok {
					c.add(f, n.Name, p)
				}
			}
			if len(holding) > 1 {
				w := k8scollect.WorkloadOf(p)
				sort.Strings(holding)
				c.add(Finding{Kind: "budget-twice", Level: Blocks, Target: w, Who: owner(w, "The budgets belong to the workload."),
					Text: fmt.Sprintf("%d budgets select the pods of %s (%s). Kubernetes evicts no pod that has more than one", len(holding), w, strings.Join(holding, ", ")),
					Next: "keep one of them", Check: kubectl("get pdb -n %s", p.Namespace)}, n.Name, p)
			}
		}
		c.runsOut(n.Name)
	}
}

func rule(b *policyv1.PodDisruptionBudget) string {
	if v := b.Spec.MinAvailable; v != nil {
		return "minAvailable " + v.String()
	} else if v := b.Spec.MaxUnavailable; v != nil {
		return "maxUnavailable " + v.String()
	}
	return "its rule"
}

// full explains a budget that allows no eviction now.
func full(b *policyv1.PodDisruptionBudget) (Finding, bool) {
	ref := model.ResourceRef{Kind: "pdb", Namespace: b.Namespace, Name: b.Name}
	f := Finding{Level: Blocks, Target: ref, Check: kubectl("get pdb %s -n %s", b.Name, b.Namespace)}
	for _, cond := range b.Status.Conditions {
		if cond.Type == policyv1.DisruptionAllowedCondition && cond.Reason == policyv1.SyncFailedReason && b.Status.DisruptionsAllowed == 0 {
			f.Kind, f.Text = "budget-cannot-count", fmt.Sprintf("Budget %s allows no eviction, because Kubernetes cannot count its pods: %s", b.Name, strings.TrimRight(redact.Scrub(cond.Message), ". "))
			f.Who, f.Next = unclear("The selector can match the wrong pods, or their controller has no scale."), "repair the selector of the budget"
			return f, true
		}
	}
	if !k8scollect.BudgetFull(b) {
		return f, false
	}
	s := b.Status
	switch {
	case s.DesiredHealthy >= s.ExpectedPods:
		f.Kind, f.Text = "budget-never", fmt.Sprintf("Budget %s never allows an eviction: %s needs %d of %d pods", b.Name, rule(b), s.DesiredHealthy, s.ExpectedPods)
		f.Who, f.Next = owner(ref, "The budget and the replicas belong to the workload."), "run one more replica than the budget needs, or let the budget allow one pod to go"
	case s.CurrentHealthy < s.ExpectedPods:
		f.Kind, f.Text = "budget-broken", fmt.Sprintf("Budget %s allows no eviction, because only %d of %d pods are healthy and %s needs %d", b.Name, s.CurrentHealthy, s.ExpectedPods, rule(b), s.DesiredHealthy)
		f.Who, f.Next = unclear("It depends on why the pods are not healthy."), "repair the pods of the budget first: kubetective scan -n "+b.Namespace
	default:
		f.Kind, f.Text = "budget-full", fmt.Sprintf("Budget %s allows no eviction right now (%s)", b.Name, rule(b))
		f.Who, f.Next = unclear("Another eviction can be going on."), "wait a minute and check again"
	}
	return f, true
}

// runsOut finds budgets that allow some evictions, but fewer than the pods of this
// node that can start nowhere else. The drain takes the first ones and then waits.
func (c *check) runsOut(node string) {
	for _, b := range c.budgets {
		var held []*corev1.Pod
		for _, p := range c.stuck[node] {
			if b.Namespace == p.Namespace && k8scollect.BudgetHolds(b, p) {
				held = append(held, p)
			}
		}
		if allowed := int(b.Status.DisruptionsAllowed); allowed > 0 && len(held) > allowed {
			ref := model.ResourceRef{Kind: "pdb", Namespace: b.Namespace, Name: b.Name}
			for _, p := range held {
				c.add(Finding{Kind: "budget-runs-out", Level: Blocks, Target: ref, Who: unclear("More room, other rules for the pods or another budget can solve it."),
					Text: fmt.Sprintf("Budget %s allows %d eviction(s), and %d of its pods on node %s fit on no other node. The drain waits after the first %d", b.Name, allowed, len(held), node, allowed),
					Next: "make room on other nodes for these pods first", Check: kubectl("get pdb %s -n %s", b.Name, b.Namespace)}, node, p)
			}
		}
	}
}

// checkWebhooks looks for webhooks that new pods wait for and that a drain takes
// away, because all of their ready pods are on one node.
func (c *check) checkWebhooks(ctx context.Context) {
	hooks, err := k8scollect.PodHooks(ctx, c.client)
	c.gap("admission webhooks", "webhooks that refuse new pods while they restart", Hurts, err)
	services := map[string]*corev1.Service{}
	unread := error(nil)
	for _, h := range hooks {
		key := h.Namespace + "/" + h.Service
		svc, asked := services[key]
		if !asked {
			s, err := c.client.CoreV1().Services(h.Namespace).Get(ctx, h.Service, metav1.GetOptions{})
			if err == nil {
				svc = s
			} else if !apierrors.IsNotFound(err) {
				unread = err
			}
			services[key] = svc
		}
		if svc == nil || len(svc.Spec.Selector) == 0 {
			continue // a scan reports a Service that is gone
		}
		c.webhook(ctx, h, svc)
	}
	c.gap("services", "webhooks that refuse new pods while they restart", Hurts, unread)
}

func (c *check) webhook(ctx context.Context, h k8scollect.PodHook, svc *corev1.Service) {
	var ready []*corev1.Pod
	sel := labels.SelectorFromSet(svc.Spec.Selector)
	for _, p := range c.all {
		if p.Namespace == svc.Namespace && p.DeletionTimestamp == nil && sel.Matches(labels.Set(p.Labels)) && podReady(p) {
			ready = append(ready, p)
		}
	}
	if len(ready) == 0 {
		return
	}
	node := ready[0].Spec.NodeName
	for _, p := range ready {
		if p.Spec.NodeName != node || stays(p) {
			return
		}
	}
	if !c.targeted(node) {
		return
	}
	how := "one pod"
	if len(ready) > 1 {
		how = fmt.Sprintf("%d pods, all on node %s", len(ready), node)
	}
	f := Finding{Kind: "webhook-one-node", Level: Hurts, Target: h.Config, Who: setup,
		Text: fmt.Sprintf("Webhook %s has %s behind Service %s/%s. While it moves, the new pods that the webhook matches are refused, because its failurePolicy is Fail", h.Name, how, h.Namespace, h.Service),
		Next: "run a second replica on another node before the upgrade", Check: kubectl("get endpointslices -l kubernetes.io/service-name=%s -n %s", h.Service, h.Namespace)}
	if c.matchesOwn(ctx, h, ready[0]) {
		f.Text += ". It matches its own pods too, so it may not come back by itself"
		f.Next = "keep the webhook away from its own namespace, and run a second replica on another node before the upgrade"
	}
	for _, p := range ready {
		c.add(f, node, p)
	}
}

func (c *check) matchesOwn(ctx context.Context, h k8scollect.PodHook, p *corev1.Pod) bool {
	matches := func(sel *metav1.LabelSelector, have map[string]string) bool {
		s, err := metav1.LabelSelectorAsSelector(sel)
		return sel == nil || err == nil && s.Matches(labels.Set(have))
	}
	if h.Conditional || !matches(h.Objects, p.Labels) {
		return false
	}
	if h.Namespaces == nil || len(h.Namespaces.MatchLabels)+len(h.Namespaces.MatchExpressions) == 0 {
		return true
	}
	// Asked once, because a server that hangs would hold up every webhook.
	ns, asked := c.namespaces[p.Namespace]
	if !asked {
		var err error
		if ns, err = c.client.CoreV1().Namespaces().Get(ctx, p.Namespace, metav1.GetOptions{}); err != nil {
			ns = nil
			if !apierrors.IsNotFound(err) {
				c.gap("namespaces", "whether a webhook matches its own pods", Note, err)
			}
		}
		if c.namespaces == nil {
			c.namespaces = map[string]*corev1.Namespace{}
		}
		c.namespaces[p.Namespace] = ns
	}
	return ns != nil && matches(h.Namespaces, ns.Labels)
}

func podReady(p *corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(cond corev1.PodCondition) bool {
		return cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue
	})
}

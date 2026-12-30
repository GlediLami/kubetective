package upgrade

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"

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
	if !ok || c.to == 0 || nodeunusable.Virtual(n.Labels, v) || c.to-k <= nodeunusable.Behind(k) {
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
			} else if len(live[w.String()]) == 1 && w.Kind != "job" && w.Kind != "cronjob" && c.unheld(p, 1) {
				has := "has no budget"
				if len(c.budgetsOf(p)) > 0 {
					has = "its budget lets that one go"
				}
				c.add(Finding{Kind: "single-replica", Level: Note, Target: w, Who: owner(w, "The owner decides whether a short downtime is fine."),
					Text: w.String() + " runs one pod and " + has + ", so it is down until the new pod is ready",
					Next: "run a second replica, if a downtime is not fine"}, n.Name, p)
			}
			c.checkGrace(p, w, n.Name)
			c.checkStorage(p, w, n.Name)
			for _, f := range p.Finalizers {
				if f != jobFinalizer {
					c.add(Finding{Kind: "pod-finalizer", Level: Note, Target: w, Who: unclear("The controller behind the finalizer has to remove it."),
						names: []string{f}, say: func(l []string) (string, string) {
							return fmt.Sprintf("Pods of %s have the finalizer %s, so the drain waits until its controller removes it", w, strings.Join(l, " and ")), ""
						},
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

// budgetsOf are the budgets that select a pod.
func (c *check) budgetsOf(p *corev1.Pod) []*policyv1.PodDisruptionBudget {
	if c.selecting == nil {
		c.selecting, c.selected = map[*corev1.Pod][]*policyv1.PodDisruptionBudget{}, map[*policyv1.PodDisruptionBudget][]*corev1.Pod{}
		by := map[string][]*corev1.Pod{}
		for _, p := range c.all {
			by[p.Namespace] = append(by[p.Namespace], p)
		}
		for _, b := range c.budgets {
			s, err := metav1.LabelSelectorAsSelector(b.Spec.Selector)
			if err != nil {
				continue // the API leaves such a budget out too
			}
			for _, p := range by[b.Namespace] {
				if s.Matches(labels.Set(p.Labels)) {
					c.selecting[p], c.selected[b] = append(c.selecting[p], b), append(c.selected[b], p)
				}
			}
		}
	}
	return c.selecting[p]
}

// unheld reports whether no budget keeps a drain from evicting n pods such as this
// one at once. Without the budgets nobody knows.
func (c *check) unheld(p *corev1.Pod, n int) bool {
	return c.counted && !slices.ContainsFunc(c.budgetsOf(p), func(b *policyv1.PodDisruptionBudget) bool {
		return k8scollect.BudgetFull(b) || int(b.Status.DisruptionsAllowed) < n
	})
}

// checkReplicas looks for workloads with several pods that can be down all the same,
// because nothing makes the drain wait for them.
func (c *check) checkReplicas() {
	type group struct {
		ref   model.ResourceRef
		live  int
		ready []*corev1.Pod
	}
	groups := map[model.ResourceRef]*group{}
	for _, p := range c.all {
		if p.DeletionTimestamp != nil || stays(p) || metav1.GetControllerOf(p) == nil {
			continue
		}
		w := k8scollect.WorkloadOf(p)
		g := groups[w]
		if g == nil {
			g = &group{ref: w}
			groups[w] = g
		}
		if g.live++; podReady(p) {
			g.ready = append(g.ready, p)
		}
	}
	for w, g := range groups {
		if g.live < 2 || len(g.ready) == 0 || w.Kind == "job" || w.Kind == "cronjob" || !c.unheld(g.ready[0], len(g.ready)) ||
			slices.ContainsFunc(g.ready, func(p *corev1.Pod) bool { return !c.targeted(p.Spec.NodeName) }) {
			continue
		}
		node := g.ready[0].Spec.NodeName
		f := Finding{Kind: "all-on-one-node", Level: Hurts, Target: w, Who: owner(w, "The owner sets the budget and the rules for where the pods run."),
			Text: fmt.Sprintf("All %d ready pods of %s are on node %s, and no budget holds them. The drain takes them together, and it is down until a new one is ready", len(g.ready), w, node),
			Next: "give it a budget that keeps one pod, and spread its pods over the nodes", Check: kubectl("get pods -n %s -o wide", w.Namespace)}
		if len(g.ready) == 1 {
			f.Text = fmt.Sprintf("The only ready pod of %s is on node %s, and no budget holds it. It is down until another one is ready", w, node)
			f.Next = "repair its other pods first: kubetective investigate " + w.String()
		}
		if slices.ContainsFunc(g.ready, func(p *corev1.Pod) bool { return p.Spec.NodeName != node }) {
			f.Kind, f.Level = "no-budget", Note
			f.Text = fmt.Sprintf("All %d ready pods of %s are on nodes that are drained, and no budget holds them. Nothing waits until a moved pod is ready, so all of them can be down at once", len(g.ready), w)
			f.Next = "give it a budget with maxUnavailable 1"
		} else if len(c.others(node)) == 0 {
			continue // only-node says for all workloads that they are down
		}
		for _, p := range g.ready {
			c.add(f, p.Spec.NodeName, p)
		}
	}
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
				names: []string{pv.Name}, say: func(l []string) (string, string) {
					return localText(w, l, node), kubectl("get pv"+strings.Repeat(" %s", len(l)), l...)
				},
				Next: "check that the upgrade keeps the disk of the node. If it does not, copy the data first"}, node, p)
		}
	}
}

func localText(w model.ResourceRef, volumes []string, node string) string {
	if len(volumes) == 1 {
		return fmt.Sprintf("%s keeps data in volume %s, which exists on node %s only. It is down until the node is back, and the data is lost if the node is replaced", w, volumes[0], node)
	}
	return fmt.Sprintf("%s keeps data in the volumes %s, and each of them exists on one node only. Its pod is down until that node is back, and the data is lost if the node is replaced", w, strings.Join(volumes, ", "))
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
		names: []string{v.HostPath.Path}, say: func(l []string) (string, string) {
			return fmt.Sprintf("%s can write to %s of its node. What it wrote does not move with the pod", w, strings.Join(l, " and ")), ""
		},
		Next: "check that nothing in it is needed, or move it to a PersistentVolumeClaim"}
	if !writes {
		f.Kind, f.Level = "host-path-read", Note
		f.say = func(l []string) (string, string) {
			return fmt.Sprintf("%s reads %s of its node, so it needs the same files on the next one", w, strings.Join(l, " and ")), ""
		}
		f.Next = "check that the other nodes have them"
	}
	c.add(f, node, p)
}

// checkBudgets reads what the budgets say about the pods that have to move.
func (c *check) checkBudgets() {
	for _, n := range c.targets {
		for _, p := range c.moved(n.Name) {
			budgets := c.budgetsOf(p)
			noRoom, several := k8scollect.HoldBack(budgets, p)
			if several {
				noRoom = nil // Kubernetes updates one of them, and the numbers of the others are old
			}
			for _, b := range noRoom {
				count := c.count(b)
				f := full(b, count)
				if n := c.stillStarting(b, count); n > 0 {
					f.Kind, f.Text = "budget-full", fmt.Sprintf("Budget %s allows no eviction right now, because %d of its pods still start (%s)", b.Name, n, rule(b))
					f.Who, f.Next = unclear("Nothing is wrong with the pods yet."), "wait until they are ready and check again"
				}
				c.add(f, n.Name, p)
			}
			if several {
				w, names := k8scollect.WorkloadOf(p), k8scollect.BudgetNames(budgets)
				c.add(Finding{Kind: "budget-twice", Level: Blocks, Target: w, Who: owner(w, "The budgets belong to the workload."),
					Text: fmt.Sprintf("%d budgets select the pods of %s (%s). Kubernetes evicts no pod that has more than one", len(names), w, strings.Join(names, ", ")),
					Next: "keep one of them", Check: kubectl("get pdb -n %s", p.Namespace)}, n.Name, p)
			}
		}
		c.runsOut(n.Name)
	}
}

// count holds the status of a budget against its pods.
func (c *check) count(b *policyv1.PodDisruptionBudget) k8scollect.BudgetCount {
	pods := c.selected[b]
	shared := slices.ContainsFunc(pods, func(p *corev1.Pod) bool { return len(c.selecting[p]) > 1 })
	return k8scollect.CountBudget(b, pods, shared, c.Now)
}

// stillStarting counts the pods that a budget waits for, when each of them is within the
// time that its probes give it. One other pod that is missing makes it 0.
func (c *check) stillStarting(b *policyv1.PodDisruptionBudget, count k8scollect.BudgetCount) int {
	if count.State != k8scollect.BudgetBroken {
		return 0
	}
	n := 0
	for _, p := range c.selected[b] {
		if p.DeletionTimestamp == nil && k8scollect.StillStarting(p, c.Now) {
			n++
		}
	}
	if count.Healthy+int32(n) < b.Status.ExpectedPods {
		return 0
	}
	return n
}

func rule(b *policyv1.PodDisruptionBudget) string {
	if v := b.Spec.MinAvailable; v != nil {
		return "minAvailable " + v.String()
	} else if v := b.Spec.MaxUnavailable; v != nil {
		return "maxUnavailable " + v.String()
	}
	return "its rule"
}

// moreRoom says what gives a budget room that needs all of its pods. More replicas
// help only when the rule leaves some of them over.
func moreRoom(b *policyv1.PodDisruptionBudget) string {
	v := b.Spec.MinAvailable
	if v == nil {
		return "let the budget allow one pod to go, such as maxUnavailable 1. More replicas do not help"
	}
	if v.Type == intstr.Int {
		return "run one more replica than the budget needs, or let the budget allow one pod to go"
	}
	share, err := intstr.GetScaledValueFromIntOrPercent(v, 100, true)
	if err != nil || share >= 100 {
		return "let the budget allow one pod to go, such as maxUnavailable 1. More replicas do not help"
	}
	return fmt.Sprintf("let the budget allow one pod to go, such as maxUnavailable 1. With %s that takes at least %d replicas, because Kubernetes rounds up", rule(b), (100+99-share)/(100-share))
}

// notCounted says what to do about a status that is behind. After some minutes only the
// control plane can change that.
func notCounted(young bool) (*model.Who, string) {
	if young {
		return unclear("That takes seconds."), "wait a minute and check again"
	}
	return &model.Who{Side: model.SidePlatform, Reason: "The disruption controller of kube-controller-manager does not count the pods."},
		"find out why kube-controller-manager does not count the pods of this budget. More pods do not help"
}

// full explains a budget that allows no eviction now.
func full(b *policyv1.PodDisruptionBudget, count k8scollect.BudgetCount) Finding {
	ref := model.ResourceRef{Kind: "pdb", Namespace: b.Namespace, Name: b.Name}
	f := Finding{Level: Blocks, Target: ref, Check: kubectl("get pdb %s -n %s", b.Name, b.Namespace)}
	s := b.Status
	switch count.State {
	case k8scollect.BudgetCannotCount:
		f.Kind, f.Text = "budget-cannot-count", fmt.Sprintf("Budget %s allows no eviction, because Kubernetes cannot count its pods: %s", b.Name, strings.TrimRight(redact.Scrub(count.Message), ". "))
		f.Who, f.Next = unclear("The selector can match the wrong pods, or their controller has no scale."), "repair the selector of the budget"
	case k8scollect.BudgetNoController:
		f.Kind, f.Text = "budget-cannot-count", fmt.Sprintf("Budget %s never allows an eviction: with %s Kubernetes counts the replicas of a controller, and the pods of this budget have none", b.Name, rule(b))
		f.Who, f.Next = owner(ref, "The budget and its pods belong to the workload."), "give the budget a whole number as minAvailable, or run the pods with a controller such as a Deployment"
	case k8scollect.BudgetNotYet:
		f.Kind, f.Text = "budget-not-counted", fmt.Sprintf("Budget %s allows no eviction, because Kubernetes has not counted its pods since it was made or changed", b.Name)
		f.Who, f.Next = notCounted(count.Young)
	case k8scollect.BudgetBehind:
		f.Kind, f.Text = "budget-not-counted", fmt.Sprintf("Budget %s allows no eviction, although %d of %d pods are ready. Kubernetes has not counted them again", b.Name, count.Healthy, s.ExpectedPods)
		f.Who, f.Next = notCounted(count.Young)
	case k8scollect.BudgetShared:
		f.Kind, f.Text = "budget-not-counted", fmt.Sprintf("Budget %s allows no eviction, although %d of %d pods are ready. Kubernetes has not counted them again, because another budget selects some of them too", b.Name, count.Healthy, s.ExpectedPods)
		f.Who, f.Next = owner(ref, "The budgets belong to the workload."), "keep one budget for each pod"
	case k8scollect.BudgetNever:
		f.Kind, f.Text = "budget-never", fmt.Sprintf("Budget %s never allows an eviction: %s needs %d of %d pods", b.Name, rule(b), s.DesiredHealthy, s.ExpectedPods)
		f.Who, f.Next = owner(ref, "The budget and the replicas belong to the workload."), moreRoom(b)
	case k8scollect.BudgetBroken:
		f.Kind, f.Text = "budget-broken", fmt.Sprintf("Budget %s allows no eviction, because only %d of %d pods are healthy and %s needs %d", b.Name, count.Healthy, s.ExpectedPods, rule(b), s.DesiredHealthy)
		f.Who, f.Next = unclear("It depends on why the pods are not healthy."), "repair the pods of the budget first: kubetective scan -n "+b.Namespace
		if s.DesiredHealthy <= 0 {
			f.Text = fmt.Sprintf("Budget %s allows no eviction, because %d of %d pods are healthy. It keeps pods that are not ready too, although %s leaves room for one", b.Name, count.Healthy, s.ExpectedPods, rule(b))
			f.Next = "set unhealthyPodEvictionPolicy of the budget to AlwaysAllow, or repair the pods first: kubetective scan -n " + b.Namespace
		}
	default:
		f.Kind, f.Text = "budget-full", fmt.Sprintf("Budget %s allows no eviction right now (%s)", b.Name, rule(b))
		f.Who, f.Next = unclear("Another eviction can be going on."), "wait a minute and check again"
	}
	return f
}

// runsOut finds budgets that allow some evictions, but fewer than the pods of this
// node that can start nowhere else. The drain takes the first ones and then waits.
func (c *check) runsOut(node string) {
	held := map[*policyv1.PodDisruptionBudget][]*corev1.Pod{}
	for _, p := range c.stuck[node] {
		for _, b := range c.budgetsOf(p) {
			if len(c.budgetsOf(p)) == 1 && k8scollect.AsksBudgets(p) && !k8scollect.GoesUnready(b, p) {
				held[b] = append(held[b], p)
			}
		}
	}
	for b, pods := range held {
		allowed := int(b.Status.DisruptionsAllowed)
		if k8scollect.BudgetFull(b) || len(pods) <= allowed {
			continue
		}
		ref := model.ResourceRef{Kind: "pdb", Namespace: b.Namespace, Name: b.Name}
		for _, p := range pods {
			c.add(Finding{Kind: "budget-runs-out", Level: Blocks, Target: ref, Who: unclear("More room, other rules for the pods or another budget can solve it."),
				Text: fmt.Sprintf("Budget %s allows %d eviction(s), and %d of its pods on node %s fit on no other node. The drain waits after the first %d", b.Name, allowed, len(pods), node, allowed),
				Next: "make room on other nodes for these pods first", Check: kubectl("get pdb %s -n %s", b.Name, b.Namespace)}, node, p)
		}
	}
}

func podReady(p *corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(cond corev1.PodCondition) bool {
		return cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue
	})
}

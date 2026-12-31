// Package upgrade says what will block or hurt when nodes are drained one after
// the other, as an upgrade of a cluster does. It only reads, and it reports what
// the objects prove. It does not play the upgrade through.
package upgrade

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze/nodeunusable"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
)

// Level orders the findings.
type Level string

const (
	// Blocks: the drain does not finish until somebody acts.
	Blocks Level = "blocks"
	// Hurts: the drain goes on, and something is lost, down or refused.
	Hurts Level = "hurts"
	// Note is good to know.
	Note Level = "note"
)

var rank = map[Level]int{Note: 0, Hurts: 1, Blocks: 2}

// Finding is one thing that a drain runs into.
type Finding struct {
	Kind   string            `json:"kind"`
	Level  Level             `json:"level"`
	Target model.ResourceRef `json:"target"`
	Nodes  []string          `json:"nodes,omitempty"`
	Pods   []string          `json:"pods,omitempty"` // namespace/name
	Text   string            `json:"text"`
	Who    *model.Who        `json:"who"`
	Next   string            `json:"next"`
	Check  string            `json:"check,omitempty"`

	// part keeps findings of one kind and object apart, such as two Services of
	// one webhook configuration.
	part string
	// names are what the pods of one finding do not share, such as their volumes, and
	// say writes the text and the command with all of them.
	names []string
	say   func(names []string) (text, check string)
}

// Gap is something that could not be read.
type Gap struct {
	Resource string `json:"resource"`
	Reason   string `json:"reason"`
	Missing  string `json:"missing"`
	// level is the worst that could have been found with it.
	level Level
}

// Result is the answer. Its JSON names are stable.
type Result struct {
	Target        string    `json:"target"`
	ServerVersion string    `json:"server_version,omitempty"`
	ToVersion     string    `json:"to_version,omitempty"`
	Nodes         []string  `json:"nodes"`
	PodsMoved     int       `json:"pods_moved"`
	Counts        Counts    `json:"counts"`
	Findings      []Finding `json:"findings"`
	Unchecked     []Gap     `json:"unchecked"`
	NotCovered    []string  `json:"not_covered"`
}

type Counts struct {
	Blocks int `json:"blocks"`
	Hurts  int `json:"hurts"`
	Notes  int `json:"notes"`
}

// NotCovered is what this check never looks at.
var NotCovered = []string{
	"pod affinity and topology spread constraints",
	"whether a cluster autoscaler adds a node",
	"webhooks that call a URL or a Service without a selector",
	"what your provider does when a drain takes too long",
	"manifests in Git or Helm that name an old API version",
	"custom resources and their operators",
}

// Options say what to check. Without Node and Selector it is every node.
type Options struct {
	Node     string
	Selector string // labels of the nodes of a pool
	To       string // the Kubernetes version after the upgrade, by default the next minor
	Now      time.Time
	// Metrics opens the metrics of the API server. Nil when there is no way to.
	Metrics func(context.Context) (io.ReadCloser, error)
}

// ErrInput marks a request that cannot be answered as it is.
var ErrInput = errors.New("invalid request")

type check struct {
	Options
	client     kubernetes.Interface
	res        *Result
	server     int // minor versions, 0 when unknown
	to         int
	targets    []*corev1.Node
	nodes      []*corev1.Node
	pods       map[string][]*corev1.Pod // by node, without the finished ones
	all        []*corev1.Pod
	budgets    []*policyv1.PodDisruptionBudget
	counted    bool // the budgets could be read
	selecting  map[*corev1.Pod][]*policyv1.PodDisruptionBudget
	selected   map[*policyv1.PodDisruptionBudget][]*corev1.Pod
	volumes    map[string]*corev1.PersistentVolume // by namespace/claim
	namespaces *namespaces
	free       map[string]corev1.ResourceList
	index      *index
	stuck      map[string][]*corev1.Pod // pods that fit on no other node, by node
	found      map[string]*Finding
}

// Run reads the cluster once. It fails only without nodes and pods.
func Run(ctx context.Context, client kubernetes.Interface, opt Options) (*Result, error) {
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	c := &check{Options: opt, client: client, found: map[string]*Finding{}, stuck: map[string][]*corev1.Pod{},
		res: &Result{Target: "cluster", Nodes: []string{}, Findings: []Finding{}, Unchecked: []Gap{}, NotCovered: slices.Clone(NotCovered)}}
	if err := c.versions(); err != nil {
		return nil, err
	}
	if err := c.readNodes(ctx); err != nil {
		return nil, err
	}
	if err := c.readPods(ctx); err != nil {
		return nil, err
	}
	c.readRest(ctx)
	c.checkNodes(ctx)
	c.checkPods()
	c.checkReplicas()
	c.checkWebhooks(ctx)
	c.checkAPIs(ctx)
	c.checkRoom(ctx) // last of what takes time, so that a deadline cuts only this
	c.checkBudgets()
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil, ctx.Err()
	}
	c.finish()
	return c.res, nil
}

func (c *check) versions() error {
	v, err := c.client.Discovery().ServerVersion()
	if err == nil {
		c.res.ServerVersion = v.GitVersion
		c.server, _ = nodeunusable.Minor(v.GitVersion)
	}
	if c.server == 0 && c.To == "" {
		c.unchecked("the version of the API server", whyNot(err), "nodes whose kubelet is too old", Hurts)
	}
	if c.To == "" {
		if c.server > 0 {
			c.to = c.server + 1
		}
	} else {
		n, ok := nodeunusable.Minor(c.To)
		if !ok {
			return fmt.Errorf("%w: %q is no Kubernetes version such as 1.35", ErrInput, c.To)
		}
		if c.server == 0 {
			c.unchecked("the version of the API server", whyNot(err), "whether "+c.To+" is newer, and hints about old API versions", Note)
		}
		if n < c.server {
			return fmt.Errorf("%w: the cluster runs %s, which is newer than %s", ErrInput, c.res.ServerVersion, c.To)
		}
		c.to = n
	}
	if c.to > 0 {
		c.res.ToVersion = fmt.Sprintf("1.%d", c.to)
	}
	return nil
}

func needs(what string, err error) error {
	if apierrors.IsForbidden(err) {
		return fmt.Errorf("this account may not list %s in the whole cluster, and without them a drain cannot be checked. deploy/rbac.yaml grants it", what)
	}
	return fmt.Errorf("list %s: %w", what, err)
}

func (c *check) readNodes(ctx context.Context) error {
	sel := labels.Everything()
	if c.Selector != "" {
		var err error
		if sel, err = labels.Parse(c.Selector); err != nil {
			return fmt.Errorf("%w: selector %q: %v", ErrInput, c.Selector, err)
		}
		c.res.Target = "nodes with " + c.Selector
	}
	if c.Node != "" {
		c.res.Target = "node/" + c.Node
	}
	list, err := c.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return needs("nodes", err)
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Name < list.Items[j].Name })
	for i := range list.Items {
		n := &list.Items[i]
		c.nodes = append(c.nodes, n)
		if (c.Node == "" || c.Node == n.Name) && sel.Matches(labels.Set(n.Labels)) {
			c.targets = append(c.targets, n)
			c.res.Nodes = append(c.res.Nodes, n.Name)
		}
	}
	if len(c.targets) == 0 {
		return fmt.Errorf("%w: the cluster has no %s", ErrInput, c.res.Target)
	}
	return nil
}

const pageSize = 500

func (c *check) readPods(ctx context.Context) error {
	c.pods = map[string][]*corev1.Pod{}
	for next := ""; ; {
		list, err := c.client.CoreV1().Pods("").List(ctx, metav1.ListOptions{Limit: pageSize, Continue: next})
		if err != nil {
			return needs("pods", err)
		}
		for i := range list.Items {
			p := &list.Items[i]
			if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
				continue // nothing of it is left on the node
			}
			c.all = append(c.all, p)
			if p.Spec.NodeName != "" {
				c.pods[p.Spec.NodeName] = append(c.pods[p.Spec.NodeName], p)
			}
		}
		if next = list.Continue; next == "" {
			break
		}
	}
	c.free = map[string]corev1.ResourceList{}
	for _, n := range c.nodes {
		free := n.Status.Allocatable.DeepCopy()
		if free == nil {
			free = corev1.ResourceList{}
		}
		for _, p := range c.pods[n.Name] {
			for name, q := range k8scollect.Requests(p) {
				have := free[name]
				have.Sub(q)
				free[name] = have
			}
		}
		c.free[n.Name] = free
	}
	for _, n := range c.targets {
		c.res.PodsMoved += len(c.moved(n.Name))
	}
	return nil
}

func (c *check) gap(resource, missing string, level Level, err error) {
	if err != nil {
		c.unchecked(resource, whyNot(err), missing, level)
	}
}

func (c *check) unchecked(resource, reason, missing string, level Level) {
	c.res.Unchecked = append(c.res.Unchecked, Gap{Resource: resource, Reason: reason, Missing: missing, level: level})
}

func whyNot(err error) string {
	if apierrors.IsForbidden(err) {
		return "no permission"
	}
	return "it could not be read"
}

func (c *check) readRest(ctx context.Context) {
	budgets, err := c.client.PolicyV1().PodDisruptionBudgets("").List(ctx, metav1.ListOptions{})
	c.gap("poddisruptionbudgets", "budgets that stop the drain", Blocks, err)
	if c.counted = err == nil; c.counted {
		for i := range budgets.Items {
			c.budgets = append(c.budgets, &budgets.Items[i])
		}
	}
	c.volumes = map[string]*corev1.PersistentVolume{}
	pvs, err := c.client.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
	c.gap("persistentvolumes", "volumes that exist on one node or in one zone only", Hurts, err)
	if err == nil {
		for i := range pvs.Items {
			if r := pvs.Items[i].Spec.ClaimRef; r != nil {
				c.volumes[r.Namespace+"/"+r.Name] = &pvs.Items[i]
			}
		}
	}
}

// moved are the pods that a drain takes from a node. The pods of a DaemonSet and
// the static ones stay.
func (c *check) moved(node string) (out []*corev1.Pod) {
	for _, p := range c.pods[node] {
		if !stays(p) {
			out = append(out, p)
		}
	}
	return out
}

func stays(p *corev1.Pod) bool {
	if _, mirror := p.Annotations[corev1.MirrorPodAnnotationKey]; mirror {
		return true
	}
	return slices.ContainsFunc(p.OwnerReferences, func(o metav1.OwnerReference) bool { return o.Kind == "DaemonSet" || o.Kind == "Node" })
}

// add keeps one finding per kind and object, and collects its nodes, pods and
// names. The worst of its pods decides what it says.
func (c *check) add(f Finding, node string, pod *corev1.Pod) {
	k := f.Kind + "/" + f.Target.String() + "/" + f.part
	have := c.found[k]
	if have == nil {
		have = &f
		c.found[k] = have
	} else {
		for _, n := range f.names {
			if !slices.Contains(have.names, n) {
				have.names = append(have.names, n)
			}
		}
		if rank[f.Level] > rank[have.Level] {
			f.Nodes, f.Pods, f.names = have.Nodes, have.Pods, have.names
			*have = f
		}
	}
	if node != "" && !slices.Contains(have.Nodes, node) {
		have.Nodes = append(have.Nodes, node)
	}
	if pod != nil {
		if name := pod.Namespace + "/" + pod.Name; !slices.Contains(have.Pods, name) {
			have.Pods = append(have.Pods, name)
		}
	}
}

func (c *check) finish() {
	for _, f := range c.found {
		sort.Strings(f.Nodes)
		sort.Strings(f.Pods)
		if f.say != nil {
			sort.Strings(f.names)
			f.Text, f.Check = f.say(f.names)
		}
		c.res.Findings = append(c.res.Findings, *f)
		switch f.Level {
		case Blocks:
			c.res.Counts.Blocks++
		case Hurts:
			c.res.Counts.Hurts++
		default:
			c.res.Counts.Notes++
		}
	}
	sort.Slice(c.res.Findings, func(i, j int) bool {
		a, b := c.res.Findings[i], c.res.Findings[j]
		if rank[a.Level] != rank[b.Level] {
			return rank[a.Level] > rank[b.Level]
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if x, y := a.Target.String(), b.Target.String(); x != y {
			return x < y
		}
		return a.part < b.part
	})
}

// Reaches reports whether something has at least this level.
func (r *Result) Reaches(l Level) bool {
	return slices.ContainsFunc(r.Findings, func(f Finding) bool { return rank[f.Level] >= rank[l] })
}

// Blind names what could not be read and could have reached this level.
func (r *Result) Blind(l Level) (out []string) {
	for _, g := range r.Unchecked {
		if g.level != "" && rank[g.level] >= rank[l] {
			out = append(out, g.Resource)
		}
	}
	return out
}

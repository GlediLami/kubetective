package scan

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/pager"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect/gitops"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/together"
)

// The kinds of a group besides those of package together.
const (
	GroupZone         = "zone"
	GroupPool         = "node-pool"
	GroupStorageClass = "storage-class"
	GroupDeploy       = "deploy"
)

// What a group rests on.
const (
	// BasisVerdict: the investigation of each workload names the same object.
	BasisVerdict = "verdict"
	// BasisComparison: the broken pods share a trait that the healthy ones do not
	// have. That is no proof of a cause.
	BasisComparison = "comparison"
)

const (
	groupMin     = 3 // workloads that a comparison needs
	groupVerdict = 2 // workloads whose verdicts have to agree
	// A trait counts when a good part of what has it is broken, when that is far
	// more than elsewhere, when most healthy pods do not have it, and when chance
	// is a poor explanation.
	groupShare  = 0.4
	groupCommon = 0.5
	groupTimes  = 3.0
	groupChance = 0.03
	maxGroups   = 5
	maxMembers  = 10
	// deployLead is how long before the first failure a deploy may have ended.
	deployLead = 30 * time.Minute
	// deployAge is how old a deploy can be that a group names.
	deployAge = 7 * 24 * time.Hour
)

// Group is what several broken workloads have in common.
type Group struct {
	ID    string `json:"id"`   // kind/name
	Kind  string `json:"kind"` // service | registry | image | admission | volume | provisioner | scheduler | configmap | secret | limitrange | node | zone | node-pool | storage-class | deploy
	Name  string `json:"name"`
	Basis string `json:"basis"` // verdict | comparison
	Text  string `json:"text"`
	// Facts say more about the object, such as since when a node is not ready.
	Facts     []string `json:"facts,omitempty"`
	Counts    *Counts  `json:"counts,omitempty"`
	Workloads []string `json:"workloads"`
	// Root is the broken workload behind a service, or the failed update that should bring
	// a missing object, if the scan found it.
	Root string `json:"root,omitempty"`
	// NotInvestigated are members that were over the limit of the scan.
	NotInvestigated int `json:"not_investigated,omitempty"`
	// Also are other traits that exactly the same pods share.
	Also []string   `json:"also,omitempty"`
	Who  *model.Who `json:"who"`
	Next string     `json:"next"`
}

// Counts hold the numbers for both sides.
type Counts struct {
	Of          string `json:"of"`     // pods | workloads
	Broken      int    `json:"broken"` // with the trait, and in the group
	BrokenTotal int    `json:"broken_total"`
	// OtherReason counts broken ones with the trait whose verdict blames something
	// that has nothing to do with it.
	OtherReason  int `json:"other_reason,omitempty"`
	Healthy      int `json:"healthy"` // with the trait
	HealthyTotal int `json:"healthy_total"`
}

// podFact is what the grouping keeps of a pod.
type podFact struct {
	workload string
	node     string
	claims   []string // namespace/name
	images   []string
	created  time.Time
	unready  time.Time // since when it is not ready
	fault    string    // of its own, see analyze.EarlierThanNode
	broken   bool
	// restarted is a pod that crashed and is ready again. It is no broken one, and no
	// sign that all is well where it runs.
	restarted bool
	losing    bool // it is up, and its workload loses one pod after the other
	// early is a pod that nobody can judge yet, so it counts for no side.
	early bool
}

// seen collects what the parts of a scan read, so that the grouping compares the
// broken workloads with the healthy ones without another list.
type seen struct {
	pods      []podFact
	workloads []gitops.Workload
	deploys   []gitops.Deploy // newest first, after byDeploy
	// restarts are the nodes that went down and came back, see nodeRestarts.
	restarts map[string]*nodeRestart
}

func factOf(p *corev1.Pod, w model.ResourceRef) podFact {
	f := podFact{workload: w.String(), node: p.Spec.NodeName, created: p.CreationTimestamp.Time}
	f.unready, f.fault = k8scollect.UnreadySince(p)
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			f.claims = append(f.claims, p.Namespace+"/"+v.PersistentVolumeClaim.ClaimName)
		}
	}
	for _, c := range p.Spec.Containers {
		f.images = append(f.images, c.Image)
	}
	return f
}

func (s *seen) pod(f podFact, reason string, back bool) {
	if s == nil {
		return
	}
	f.early = strings.HasPrefix(reason, startingAt)
	f.broken = reason != "" && !f.early
	f.restarted = back && !f.broken
	s.pods = append(s.pods, f)
}

// losing marks the pods that are up of a workload that loses one after the other. They
// are no sign that all is well where they run.
func (s *seen) losing(workload string) {
	if s == nil {
		return
	}
	for i := range s.pods {
		if p := &s.pods[i]; p.workload == workload && !p.broken {
			p.losing = true
		}
	}
}

// starting takes out of the broken workloads the ones that an investigation found to be
// on their way up.
func (s *seen) starting(broken, moved []Item) []Item {
	young := map[string]bool{}
	for _, it := range moved {
		young[it.Target.String()] = true
	}
	for i := range s.pods {
		if p := &s.pods[i]; young[p.workload] && p.broken {
			p.broken, p.early = false, true
		}
	}
	return slices.DeleteFunc(broken, func(it Item) bool { return it.Type == TypeWorkload && young[it.Target.String()] })
}

func (s *seen) workload(ref model.ResourceRef, o metav1.Object) {
	if s != nil {
		s.workloads = append(s.workloads, gitops.Workload{ResourceRef: ref, Labels: o.GetLabels(), Annotations: o.GetAnnotations()})
	}
}

// ownReasons are causes that stay when the pod moves to another node. A workload
// with one of them does not belong to a group about nodes.
var ownReasons = []model.HypothesisCategory{
	model.CatMissingSecret, model.CatMissingConfig, model.CatConfig, model.CatImage, model.CatUpstream,
	model.CatCreateBlocked, model.CatScheduling, model.CatPVC, model.CatSuspended, model.CatScaledDown,
	model.CatPermission, model.CatRollout, model.CatHPA, model.CatAutoscaling, model.CatCertificate,
	model.CatRouting, model.CatLoadBalancer, model.CatContainerStart, model.CatMemory, model.CatJob,
	model.CatCustomResource, model.CatCustom, model.CatService, model.CatDrain, model.CatReadinessGate,
	model.CatNetPolicy, model.CatTerminating, model.CatCPU, model.CatDNS, model.CatFailedUpdate, model.CatUpdateWaiting,
}

var (
	// nodeStorageRE matches the verdicts about storage that the node is behind. The
	// others are about a volume or a limit, which go with the pod.
	nodeStorageRE = regexp.MustCompile(`^(?:The disk of |The node gives |The kubelet evicted )`)
	// elsewhereRE matches a volume that another node still holds.
	elsewhereRE = regexp.MustCompile(`still attached to another node`)
)

func ownReason(kind string, it Item) bool {
	if it.Confidence < together.MinScore {
		return false
	}
	switch kind {
	case GroupStorageClass:
		// A storage class does not fill a volume.
		return it.Category == model.CatStorage || it.Category != model.CatPVC && it.Category != model.CatTerminating && slices.Contains(ownReasons, it.Category)
	case GroupDeploy:
		return slices.Contains([]model.HypothesisCategory{model.CatUpstream, model.CatNodeDown, model.CatNode, model.CatNodeUnusable, model.CatDNS}, it.Category)
	}
	switch it.Category {
	case model.CatStorage:
		return !nodeStorageRE.MatchString(it.Cause)
	case model.CatNode:
		return analyze.BlamesConsumer(it.Cause) // it filled the node
	case model.CatVolumeAttach:
		return elsewhereRE.MatchString(it.Cause)
	}
	if it.Category == model.CatImage && it.shared != nil && it.shared.Kind == together.Registry {
		return false // a node without network cannot reach the registry either
	}
	return slices.Contains(ownReasons, it.Category)
}

// grouping is one attempt to find what the broken workloads share.
type grouping struct {
	pods    []podFact
	verdict map[string]Item // investigated workloads
	order   []string        // of the verdicts
	broken  map[string]bool // all broken workloads
	early   map[string]bool // workloads that the scan holds back
	nodes   map[string]*corev1.Node
	// restarts are the nodes that went down and came back.
	restarts map[string]*nodeRestart
	now      time.Time
}

// trait is one value that pods can share, such as a node.
type trait struct {
	kind, name string
	members    map[string]bool // workloads
	counts     Counts
	chance     float64
}

func (t trait) same(o trait) bool {
	return t.counts == o.counts && len(t.members) == len(o.members) && !slices.ContainsFunc(keys(t.members), func(k string) bool { return !o.members[k] })
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// findGroups says what the broken workloads have in common. all are the broken
// workloads of the cluster, items the ones that were investigated.
func findGroups(ctx context.Context, client kubernetes.Interface, opt Options, all, items []Item, res *Result) []Group {
	out := []Group{} // never null in JSON
	g := &grouping{pods: opt.seen.pods, verdict: map[string]Item{}, broken: map[string]bool{}, early: map[string]bool{}, restarts: opt.seen.restarts, now: opt.Now}
	for _, it := range res.TooEarly {
		if it.Type == TypeWorkload {
			g.early[it.Target.String()] = true
		}
	}
	for _, it := range all {
		g.broken[it.Target.String()] = true
	}
	for _, it := range items {
		if it.Type == TypeWorkload {
			g.verdict[it.Target.String()] = it
			g.order = append(g.order, it.Target.String())
		}
	}
	taken := map[string]bool{}
	take := func(x Group) {
		for _, w := range x.Workloads {
			taken[w] = true
		}
		out = append(out, x)
	}
	for _, x := range g.byVerdict(opt) {
		take(x)
	}
	if len(g.broken)-len(taken) >= groupMin || g.hasNodeVerdict() {
		for _, x := range g.byTrait(ctx, client, opt, taken, res) {
			take(x)
		}
	}
	if len(g.broken)-len(taken) >= groupMin {
		for _, x := range g.byDeploy(opt, taken) {
			take(x)
		}
	}
	// A group of known problems is no news.
	out = slices.DeleteFunc(out, func(x Group) bool {
		return !slices.ContainsFunc(x.Workloads, func(w string) bool { _, ok := g.verdict[w]; return ok })
	})
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].Workloads) > len(out[j].Workloads) })
	return out
}

func (g *grouping) hasNodeVerdict() bool {
	n := 0
	for _, it := range g.verdict {
		if it.shared != nil && it.shared.Kind == together.Node {
			n++
		}
	}
	return n >= groupVerdict
}

// byVerdict puts together the workloads whose own facts name the same object. The
// nodes come later, where they are compared with zones and pools.
func (g *grouping) byVerdict(opt Options) []Group {
	causes, members := map[string][]*together.Cause{}, map[string][]string{}
	for _, w := range g.order {
		it := g.verdict[w]
		if it.shared == nil || it.shared.Kind == together.Node {
			continue
		}
		causes[it.shared.Key()] = append(causes[it.shared.Key()], it.shared)
		members[it.shared.Key()] = append(members[it.shared.Key()], w)
	}
	var out []Group
	for key, list := range members {
		if len(list) < groupVerdict {
			continue
		}
		c := together.Join(causes[key])
		sort.Strings(list)
		x := Group{ID: key, Kind: c.Kind, Name: c.Name, Basis: BasisVerdict, Workloads: list, Next: c.Next, Who: g.who(list)}
		x.Text = fmt.Sprintf("%d of %d broken workloads fail because %s", len(list), len(g.broken), c.Text)
		switch c.Kind {
		case together.ConfigMap, together.Secret:
			if what := c.Object(); !slices.ContainsFunc(causes[key], func(c *together.Cause) bool { return c.Lacks != "" }) {
				x.Text = fmt.Sprintf("%d of %d broken workloads need %s, which does not exist", len(list), len(g.broken), what)
			}
			x.Facts = append(x.Facts, "healthy workloads that use it are not counted, because a pod reads it only when it starts")
			x.Facts = append(x.Facts, g.deployOf(opt, taken(members, key), list)...)
		case together.Service:
			if x.Root = g.behind(c.Name); x.Root != "" {
				x.Facts = append(x.Facts, "behind it is "+x.Root+", which is broken too")
			}
			x.Facts = append(x.Facts, "healthy workloads that call it are not counted, because a scan does not look into them")
		case together.Provisioner:
			if g.broken[c.Name] {
				x.Root = c.Name
				x.Facts = append(x.Facts, c.Name+" is broken too")
			}
			x.Facts = append(x.Facts, "healthy workloads are not counted, because their volumes exist already")
		case together.Scheduler:
			if at := "pod/" + c.Pod; g.broken[at] {
				x.Root = at
			}
			x.Facts = append(x.Facts, "healthy pods are not counted, because they have their node already")
		case together.Volume:
			x.Facts = append(x.Facts, "healthy workloads that mount it are not counted, because they may only read")
		case together.LimitRange:
			x.Facts = append(x.Facts, "healthy workloads with the same limit are not counted, because they stay below it")
		case together.Admission:
			x.Facts = append(x.Facts, "pods that already run are not counted, because the rule applies to new ones")
		default:
			x.Counts = g.pulls(c, list, opt)
			since := opt.Now.Add(-opt.Since).UTC().Format("15:04 UTC")
			if x.Counts.HealthyTotal == 0 {
				x.Facts = append(x.Facts, "no healthy pod was made since "+since+", so there is nothing to compare with")
			} else {
				x.Facts = append(x.Facts, fmt.Sprintf("%d of %d healthy pods that were made since %s use %s", x.Counts.Healthy, x.Counts.HealthyTotal, since, c.Name))
			}
			x.Facts = append(x.Facts, g.heldBack(func(p podFact) bool { return slices.ContainsFunc(p.images, func(i string) bool { return uses(c, i) }) })...)
			if x.Counts.Healthy > 0 && c.Problem == "registry" {
				x.Facts = append(x.Facts, "so the registry answers some nodes, or they had the image already")
			}
		}
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// taken are the workloads of the other groups.
func taken(members map[string][]string, but string) map[string]bool {
	out := map[string]bool{}
	for key, list := range members {
		for _, w := range list {
			out[w] = key != but && len(list) >= groupVerdict
		}
	}
	return out
}

// deployOf names the deploy that came shortly before all of these workloads broke. It can
// be the one that took away what they need.
func (g *grouping) deployOf(opt Options, taken map[string]bool, list []string) []string {
	for _, d := range g.byDeploy(opt, taken) {
		if !slices.ContainsFunc(list, func(w string) bool { return !slices.Contains(d.Workloads, w) }) {
			return []string{"all of them belong to " + d.Name + ", and " + strings.Replace(d.Facts[0], "it was", "that was", 1)}
		}
	}
	return nil
}

// behind is the broken workload that serves a service, or "" when none does.
func (g *grouping) behind(service string) string {
	for _, w := range g.order {
		if slices.Contains(g.verdict[w].serves, service) {
			return w
		}
	}
	return ""
}

// pulls counts who else uses the image or the registry. Only a new pod had to
// pull, so older ones say nothing.
func (g *grouping) pulls(c *together.Cause, list []string, opt Options) *Counts {
	n := &Counts{Of: "pods"}
	for _, p := range g.pods {
		if p.broken {
			n.BrokenTotal++
			if slices.Contains(list, p.workload) {
				n.Broken++
			}
			continue
		}
		if p.early || p.created.Before(opt.Now.Add(-opt.Since)) {
			continue
		}
		n.HealthyTotal++
		if slices.ContainsFunc(p.images, func(i string) bool { return uses(c, i) }) {
			n.Healthy++
		}
	}
	return n
}

func uses(c *together.Cause, image string) bool {
	if c.Kind == together.Registry {
		return together.RegistryOf(image) == c.Name
	}
	return image == c.Name
}

// heldBack names the workloads that share what a group shares, and that nobody can
// judge yet. They are no members and no healthy ones.
func (g *grouping) heldBack(shares func(podFact) bool) []string {
	names := map[string]bool{}
	for _, p := range g.pods {
		if p.early && g.early[p.workload] && shares(p) {
			names[p.workload] = true
		}
	}
	return heldBack(keys(names))
}

func heldBack(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%s for %d more, which count for neither side: %s", tooEarlyText, len(names), some(names, maxExamples))}
}

// poolLabels name the node pool at the usual providers.
var poolLabels = []string{
	"cloud.google.com/gke-nodepool", "eks.amazonaws.com/nodegroup", "karpenter.sh/nodepool", "alpha.eksctl.io/nodegroup-name",
	"kubernetes.azure.com/agentpool", "agentpool", "worker.gardener.cloud/pool", "doks.digitalocean.com/node-pool",
	"k8s.scaleway.com/pool-name", "node.cluster.x-k8s.io/machinedeployment", "nodepool", "ibm-cloud.kubernetes.io/worker-pool-name",
}

func poolOf(n *corev1.Node) (label, name string) {
	for _, l := range poolLabels {
		if v := n.Labels[l]; v != "" {
			return l, v
		}
	}
	return "", ""
}

func zoneOf(n *corev1.Node) (label, name string) {
	for _, l := range []string{corev1.LabelTopologyZone, corev1.LabelFailureDomainBetaZone} {
		if v := n.Labels[l]; v != "" {
			return l, v
		}
	}
	return "", ""
}

// byTrait compares where the broken and the healthy pods run and what storage
// they use. The best explained trait comes first, and what it covers is out for
// the next one.
func (g *grouping) byTrait(ctx context.Context, client kubernetes.Interface, opt Options, taken map[string]bool, res *Result) []Group {
	list, ok := k8scollect.AllNodes(ctx, client)
	if !ok {
		res.uncheck("nodes")
	}
	g.nodes = map[string]*corev1.Node{}
	for i := range list {
		g.nodes[list[i].Name] = &list[i]
	}
	classes := g.storageClasses(ctx, client, opt, taken, res)
	// From the most specific to the widest. The order decides between equals.
	dims := []struct {
		kind string
		of   func(podFact) []string
	}{
		{together.Node, func(p podFact) []string { return one(p.node) }},
		{GroupStorageClass, func(p podFact) []string {
			var out []string
			for _, c := range p.claims {
				if s := classes[c]; s != "" && !slices.Contains(out, s) {
					out = append(out, s)
				}
			}
			return out
		}},
		{GroupPool, func(p podFact) []string { return g.label(p, poolOf) }},
		{GroupZone, func(p podFact) []string { return g.label(p, zoneOf) }},
	}
	var out []Group
	done := map[string]bool{}
	for w := range taken {
		done[w] = true
	}
	for len(out) < maxGroups {
		var best []trait
		for _, d := range dims {
			for _, t := range g.compare(d.kind, d.of, done) {
				switch {
				case len(best) == 0 || t.chance < best[0].chance && !t.same(best[0]):
					best = []trait{t}
				case t.same(best[0]):
					best = append(best, t)
				}
			}
		}
		if len(best) == 0 {
			break
		}
		x := g.group(best)
		for _, d := range dims {
			if d.kind == x.Kind {
				x.Facts = append(x.Facts, g.heldBack(func(p podFact) bool { return slices.Contains(d.of(p), x.Name) })...)
			}
		}
		for _, w := range x.Workloads {
			done[w] = true
		}
		out = append(out, x)
	}
	return out
}

func one(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func (g *grouping) label(p podFact, of func(*corev1.Node) (string, string)) []string {
	n := g.nodes[p.node]
	if n == nil {
		return nil
	}
	_, v := of(n)
	return one(v)
}

// compare finds the values of one trait that separate broken from healthy. The
// unit is a workload at a value: ten pods of one Deployment are not ten facts.
func (g *grouping) compare(kind string, of func(podFact) []string, done map[string]bool) []trait {
	type side struct{ broken, other, healthy int }
	at := map[string]map[string]*side{} // value, workload
	earlier := g.beforeNode(kind)       // workloads that failed before their node did
	outside := map[string]bool{}        // workloads that also fail without the value they have elsewhere
	values := map[string]map[string]bool{}
	var brokenPods, healthyPods int
	for _, p := range g.pods {
		if p.restarted || p.losing || p.early {
			continue
		}
		if p.broken {
			brokenPods++
		} else {
			healthyPods++
		}
		vs := of(p)
		if p.broken {
			if len(vs) == 0 {
				outside[p.workload] = true
			}
			if values[p.workload] == nil {
				values[p.workload] = map[string]bool{}
			}
			for _, v := range vs {
				values[p.workload][v] = true
			}
		}
		for _, v := range vs {
			if at[v] == nil {
				at[v] = map[string]*side{}
			}
			s := at[v][p.workload]
			if s == nil {
				s = &side{}
				at[v][p.workload] = s
			}
			if p.broken {
				s.broken++
			} else {
				s.healthy++
			}
		}
	}
	// A workload fits when all its broken pods have the value and its own verdict
	// does not say something else.
	fits := func(w string) bool {
		it, investigated := g.verdict[w]
		return g.broken[w] && !outside[w] && !earlier[w] && !done[w] && len(values[w]) == 1 && !(investigated && ownReason(kind, it))
	}
	var allBroken, allHealthy int
	for _, ws := range at {
		for _, s := range ws {
			if s.broken > 0 {
				allBroken++
			} else {
				allHealthy++
			}
		}
	}
	var out []trait
	for v, ws := range at {
		t := trait{kind: kind, name: v, members: map[string]bool{}, counts: Counts{Of: "pods", BrokenTotal: brokenPods, HealthyTotal: healthyPods}}
		brokenHere, healthyHere := 0, 0
		for w, s := range ws {
			t.counts.Healthy += s.healthy
			switch {
			case s.broken == 0:
				healthyHere++
			case fits(w):
				t.members[w] = true
				t.counts.Broken += s.broken
			default:
				brokenHere++
				t.counts.OtherReason += s.broken
			}
		}
		k := len(t.members)
		// A node that is not ready is a fact, and needs no luck to be ruled out.
		sure := kind == together.Node && k >= groupVerdict && (g.sayNode(t.members, v) >= groupVerdict || g.nodeSince(v) != "")
		if k < groupMin && !sure {
			continue
		}
		// What fails here for another reason counts for neither side.
		elsewhere := allBroken - brokenHere - k
		t.chance = chance(k, k+healthyHere, k+elsewhere, k+elsewhere+allHealthy) * float64(len(at))
		if sure {
			t.chance = min(t.chance, 0.5) // it only orders
			out = append(out, t)
			continue
		}
		share := float64(t.counts.Broken) / float64(t.counts.Broken+t.counts.Healthy)
		restBroken, restHealthy := brokenPods-t.counts.Broken-t.counts.OtherReason, healthyPods-t.counts.Healthy
		if restHealthy == 0 || share < groupShare || float64(t.counts.Healthy) > groupCommon*float64(healthyPods) || t.chance > groupChance {
			continue
		}
		if rest := float64(restBroken) / float64(restBroken+restHealthy); share < groupTimes*rest {
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].chance != out[j].chance {
			return out[i].chance < out[j].chance
		}
		return out[i].name < out[j].name
	})
	return out
}

// beforeNode finds the workloads whose broken pods all failed by themselves before their node did. A
// node, a pool or a zone that is down does not explain them.
func (g *grouping) beforeNode(kind string) map[string]bool {
	out := map[string]bool{}
	if kind == GroupStorageClass {
		return out
	}
	later := map[string]bool{}
	for _, p := range g.pods {
		if !p.broken {
			continue
		}
		if p.fault == analyze.FaultLimit || analyze.EarlierThanNode(p.unready, downSince(g.nodes[p.node]), p.fault) {
			out[p.workload] = true
		} else {
			later[p.workload] = true
		}
	}
	maps.DeleteFunc(out, func(w string, _ bool) bool { return later[w] })
	return out
}

func (g *grouping) nodeSince(name string) string { return notReady(g.nodes[name]) }

// sayNode counts the members whose own verdict blames the node.
func (g *grouping) sayNode(members map[string]bool, node string) int {
	n := 0
	for w := range members {
		if c := g.verdict[w].shared; c != nil && c.Kind == together.Node && c.Name == node {
			n++
		}
	}
	return n
}

// saidOfNode are the problems of the node in the verdicts of the members.
func (g *grouping) saidOfNode(members map[string]bool, node string) []string {
	n := map[string]int{}
	for w := range members {
		if c := g.verdict[w].shared; c != nil && c.Kind == together.Node && c.Name == node {
			n[c.Text]++
		}
	}
	var out []string
	for text, k := range n {
		if since := g.nodeSince(node); since != "" {
			text = strings.TrimSuffix(text, ", since "+since) // the group says it already
		}
		out = append(out, fmt.Sprintf("the facts of %d of these workloads say: %s", k, text))
	}
	sort.Strings(out)
	return out
}

// chance is how likely it is that at least k of the n picks are broken, when
// broken of total are (the one-sided test of Fisher).
func chance(k, n, broken, total int) float64 {
	choose := func(n, k int) float64 {
		a, _ := math.Lgamma(float64(n + 1))
		b, _ := math.Lgamma(float64(k + 1))
		c, _ := math.Lgamma(float64(n - k + 1))
		return a - b - c
	}
	p := 0.0
	for i := k; i <= min(n, broken); i++ {
		if n-i > total-broken {
			continue
		}
		p += math.Exp(choose(broken, i) + choose(total-broken, n-i) - choose(total, n))
	}
	return min(p, 1)
}

var kindWords = map[string]string{
	together.Node: "node", GroupDeploy: "deploy", GroupZone: "zone", GroupPool: "node pool", GroupStorageClass: "storage class",
}

func (g *grouping) group(best []trait) Group {
	t := best[0]
	x := Group{ID: t.kind + "/" + t.name, Kind: t.kind, Name: t.name, Basis: BasisComparison, Counts: &t.counts, Workloads: keys(t.members)}
	verb := "run in"
	switch t.kind {
	case together.Node:
		verb = "run on"
	case GroupStorageClass:
		verb = "use"
	}
	x.Text = fmt.Sprintf("%d of %d broken pods %s %s %s, and %d of %d healthy ones", t.counts.Broken, t.counts.BrokenTotal, verb, kindWords[t.kind], t.name, t.counts.Healthy, t.counts.HealthyTotal)
	if n := t.counts.OtherReason; n > 0 {
		x.Facts = append(x.Facts, fmt.Sprintf("%d more broken pod(s) there have another reason, or fail elsewhere too", n))
	}
	for _, o := range best[1:] {
		x.Also = append(x.Also, kindWords[o.kind]+" "+o.name)
	}
	for w := range t.members {
		if _, ok := g.verdict[w]; !ok {
			x.NotInvestigated++
		}
	}
	x.Who = &model.Who{Side: model.SideUnclear, Reason: "The numbers show what the pods have in common, and not why they fail."}
	switch t.kind {
	case together.Node:
		x.Next = together.NextForNode(t.name)
		n := g.nodes[t.name]
		// Every investigated member names the node.
		agreed := x.NotInvestigated < len(x.Workloads) && g.sayNode(t.members, t.name) == len(x.Workloads)-x.NotInvestigated
		if agreed {
			x.Basis, x.Who = BasisVerdict, g.who(slices.DeleteFunc(keys(t.members), func(w string) bool { _, ok := g.verdict[w]; return !ok }))
		}
		x.Facts = append(g.saidOfNode(t.members, t.name), x.Facts...)
		if k := len(g.restartedOn(t.name)); k > 0 {
			x.Facts = append(x.Facts, fmt.Sprintf("%d more workload(s) there restarted and are ready again", k))
		}
		if r := g.restarts[t.name]; r != nil {
			x.Facts = append([]string{analyze.NodeRestarted("the node", r.at, r.ready, g.now)}, x.Facts...)
		}
		if s := notReady(n); s != "" {
			x.Facts = append([]string{"the node is not ready since " + s}, x.Facts...)
			x.Who = &model.Who{Side: model.SidePlatform, Reason: "The node is not ready."}
		} else if n != nil && n.Spec.Unschedulable {
			x.Facts = append([]string{"the node is cordoned"}, x.Facts...)
		}
		for _, p := range pressures(n) {
			if !strings.Contains(strings.Join(x.Facts, " "), p) {
				x.Facts = append([]string{"the node reports " + p + " now"}, x.Facts...)
			}
		}
	case GroupZone, GroupPool:
		of := zoneOf
		if t.kind == GroupPool {
			of = poolOf
		}
		total, down, label := 0, 0, ""
		for _, n := range g.nodes {
			if l, v := of(n); v == t.name {
				total, label = total+1, l
				if notReady(n) != "" {
					down++
				}
			}
		}
		x.Facts = append([]string{fmt.Sprintf("%d of its %d nodes are not ready", down, total)}, x.Facts...)
		if down > 0 && 2*down >= total {
			x.Who = &model.Who{Side: model.SidePlatform, Reason: fmt.Sprintf("%d of the %d nodes there are not ready.", down, total)}
		}
		x.Next = "kubectl get nodes -l " + label + "=" + t.name
	case GroupStorageClass:
		x.Next = "kubectl describe storageclass " + t.name
	}
	return x
}

// restartedOn are the workloads with a pod on the node that crashed and is ready
// again, without those that are broken elsewhere.
func (g *grouping) restartedOn(node string) []string {
	on := map[string]bool{}
	for _, p := range g.pods {
		if p.restarted && p.node == node && !g.broken[p.workload] {
			on[p.workload] = true
		}
	}
	return keys(on)
}

// restartsOnNode finds a node where more workloads restarted than chance
// explains. Nothing is broken there now, so it is a note and no group. A node that has
// a line already gets no second one.
func restartsOnNode(opt Options, listed []Item, groups []Group, notes []string) []string {
	g := &grouping{pods: opt.seen.pods}
	at, on := map[string]map[string]bool{}, map[string]map[string]bool{} // node, workload
	restarted, all := 0, 0
	for _, p := range g.pods {
		if p.node == "" || p.broken || p.early {
			continue
		}
		if at[p.node] == nil {
			at[p.node], on[p.node] = map[string]bool{}, map[string]bool{}
		}
		if !at[p.node][p.workload] {
			at[p.node][p.workload] = true
			all++
		}
		if p.restarted && !on[p.node][p.workload] {
			on[p.node][p.workload] = true
			restarted++
		}
	}
	var out []string
	for _, node := range keys(at) {
		k, n := len(on[node]), len(at[node])
		news := slices.ContainsFunc(listed, func(it Item) bool { return on[node][it.Target.String()] })
		named := slices.ContainsFunc(groups, func(x Group) bool { return x.ID == together.Node+"/"+node }) ||
			slices.ContainsFunc(notes, func(s string) bool { return strings.HasSuffix(s, " investigate node/"+node) })
		if k < groupMin || !news || named || chance(k, n, restarted, all)*float64(len(at)) > groupChance {
			continue
		}
		out = append(out, fmt.Sprintf("%d of the %d workloads that restarted and are ready again run on node %s, and %d of the %d others, so look at the node: %s. Next: kubetective investigate node/%s",
			k, restarted, node, n-k, all-restarted, some(keys(on[node]), maxExamples), node))
	}
	return out
}

// notReady says since when a node is not ready, or "" when it is.
func notReady(n *corev1.Node) string {
	if at := downSince(n); !at.IsZero() {
		return at.UTC().Format("2006-01-02 15:04 UTC")
	}
	return ""
}

func downSince(n *corev1.Node) time.Time {
	if n == nil {
		return time.Time{}
	}
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue {
			return c.LastTransitionTime.Time
		}
	}
	return time.Time{}
}

// storageClasses maps the claims to their class. They are read only when enough
// broken workloads have one.
func (g *grouping) storageClasses(ctx context.Context, client kubernetes.Interface, opt Options, taken map[string]bool, res *Result) map[string]string {
	with := map[string]bool{}
	for _, p := range g.pods {
		if p.broken && len(p.claims) > 0 && !taken[p.workload] {
			with[p.workload] = true
		}
	}
	out := map[string]string{}
	if len(with) < groupMin {
		return out
	}
	p := pager.New(func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
		return client.CoreV1().PersistentVolumeClaims(opt.Namespace).List(ctx, o)
	})
	p.PageSize = pageSize
	if err := p.EachListItem(ctx, metav1.ListOptions{}, func(o runtime.Object) error {
		if c := o.(*corev1.PersistentVolumeClaim); c.Spec.StorageClassName != nil {
			out[c.Namespace+"/"+c.Name] = *c.Spec.StorageClassName
		}
		return nil
	}); err != nil {
		res.uncheck("persistentvolumeclaims")
	}
	return out
}

// who is the answer that all investigated members give, or unclear.
func (g *grouping) who(list []string) *model.Who {
	answers := make([]*model.Who, len(list))
	for i, w := range list {
		answers[i] = g.verdict[w].Who
	}
	return together.Who(answers)
}

// byDeploy finds a deploy of Flux or Argo CD that came shortly before several of
// its workloads broke, while the workloads of others are fine.
func (g *grouping) byDeploy(opt Options, taken map[string]bool) []Group {
	since := map[string]time.Time{} // when the first broken pod of a workload was made
	for _, p := range g.pods {
		if t, ok := since[p.workload]; p.broken && (!ok || p.created.Before(t)) {
			since[p.workload] = p.created
		}
	}
	healthy := 0
	var brokenOnes []gitops.Workload
	for _, w := range opt.seen.workloads {
		switch {
		case g.broken[w.String()]:
			brokenOnes = append(brokenOnes, w)
		case !g.early[w.String()]:
			healthy++
		}
	}
	sort.SliceStable(opt.seen.deploys, func(i, j int) bool { return opt.seen.deploys[i].Finished.After(opt.seen.deploys[j].Finished) })
	var out []Group
	for _, d := range opt.seen.deploys {
		n := &Counts{Of: "workloads", BrokenTotal: len(g.broken), HealthyTotal: healthy}
		var list []string
		for _, w := range brokenOnes {
			ref := w.String()
			made, ok := since[ref]
			if taken[ref] || !ok || made.Before(d.Started) || made.Sub(d.Finished) > deployLead || !d.Manages(w) {
				continue
			}
			if it, ok := g.verdict[ref]; ok && ownReason(GroupDeploy, it) {
				n.OtherReason++
				continue
			}
			list = append(list, ref)
		}
		if n.Broken = len(list); n.Broken < groupMin {
			continue
		}
		var early []string
		for _, w := range opt.seen.workloads {
			switch {
			case g.broken[w.String()] || !d.Manages(w):
			case g.early[w.String()]:
				early = append(early, w.String())
			default:
				n.Healthy++
			}
		}
		if float64(n.Healthy) > groupCommon*float64(healthy) || healthy == n.Healthy || float64(n.Broken)/float64(n.Broken+n.Healthy) < groupShare {
			continue
		}
		rest := n.BrokenTotal - n.Broken - n.OtherReason
		if chance(n.Broken, n.Broken+n.Healthy, n.Broken+rest, n.Broken+rest+healthy)*float64(len(opt.seen.deploys)) > groupChance {
			continue
		}
		sort.Strings(list)
		what := d.Ref.String()
		x := Group{ID: GroupDeploy + "/" + what, Kind: GroupDeploy, Name: what, Basis: BasisComparison, Counts: n, Workloads: list, Next: "read what " + what + " changed at that time, and compare it with the cause of each workload"}
		x.Text = fmt.Sprintf("%d of %d broken workloads belong to %s, and %d of %d healthy ones", n.Broken, n.BrokenTotal, what, n.Healthy, n.HealthyTotal)
		fact := "it was deployed at " + d.Finished.UTC().Format("2006-01-02 15:04 UTC")
		if d.Revision != "" {
			fact += " with revision " + shortRevision(d.Revision)
		}
		x.Facts = append(x.Facts, fact+", and the broken pods were made after that started")
		if n.OtherReason > 0 {
			x.Facts = append(x.Facts, fmt.Sprintf("%d more broken workload(s) of it have another reason", n.OtherReason))
		}
		x.Facts = append(x.Facts, heldBack(early)...)
		for _, w := range list {
			if _, ok := g.verdict[w]; !ok {
				x.NotInvestigated++
			}
			taken[w] = true
		}
		x.Who = &model.Who{Side: model.SideUnclear, Reason: "The deploy came before the failures. That is no proof that it caused them."}
		out = append(out, x)
	}
	return out
}

// shortRevision cuts a commit, and leaves a version alone.
func shortRevision(s string) string {
	if i := strings.LastIndexAny(s, ":@"); i >= 0 && len(s)-i > 13 {
		return s[:i+1+12]
	}
	if len(s) == 40 {
		return s[:12]
	}
	return s
}

// linkGroups writes the groups into the result and into their items.
func (r *Result) linkGroups(groups []Group) {
	r.Groups = groups
	for _, g := range groups {
		for i := range r.Items {
			if r.Items[i].Type == TypeWorkload && slices.Contains(g.Workloads, r.Items[i].Target.String()) {
				r.Items[i].Group = g.ID
			}
		}
	}
}

const groupsHead = "What the broken workloads have in common"

// lines are the text of a group without its first line.
func (x Group) lines() []string {
	var out []string
	if x.Basis == BasisComparison {
		out = append(out, "a common trait, not a proven cause")
	}
	out = append(out, x.Facts...)
	if len(x.Also) > 0 {
		out = append(out, "the same pods share "+strings.Join(x.Also, " and ")+", so the numbers do not tell these apart")
	}
	s := fmt.Sprintf("%d workloads: %s", len(x.Workloads), some(x.Workloads, maxMembers))
	if x.NotInvestigated > 0 {
		s += fmt.Sprintf(" (%d not investigated)", x.NotInvestigated)
	}
	return append(out, s)
}

func (r *Result) groups(w io.Writer) {
	if len(r.Groups) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s:\n", groupsHead)
	for i, x := range r.Groups {
		fmt.Fprintf(w, "\n  %s. %s\n", letter(i), x.Text)
		for _, l := range x.lines() {
			fmt.Fprintf(w, "     %s\n", l)
		}
		fmt.Fprintf(w, "     who acts: %s\n     next: %s\n", x.Who.Label(), x.Next)
	}
	if n := r.ungrouped(); n > 0 {
		fmt.Fprintf(w, "\n  %d problem(s) below belong to none of these\n", n)
	}
}

func (r *Result) mdGroups(w io.Writer, esc func(string) string) {
	if len(r.Groups) == 0 {
		return
	}
	fmt.Fprintf(w, "### %s\n\n| | In common | Who acts | Next |\n|---|---|---|---|\n", groupsHead)
	for i, x := range r.Groups {
		fmt.Fprintf(w, "| %s | %s | %s | %s |\n", letter(i), esc(x.Text+". "+sentences(x.lines())), esc(x.Who.Label()), esc(x.Next))
	}
	fmt.Fprintln(w)
}

func (r *Result) ungrouped() int {
	n := 0
	for _, it := range r.Items {
		root := slices.ContainsFunc(r.Groups, func(x Group) bool { return x.Root == it.Target.String() })
		if it.Group == "" && !root {
			n++
		}
	}
	return n
}

// letter names a group, because the items have numbers.
func letter(i int) string {
	if i < 26 {
		return string(rune('A' + i))
	}
	return fmt.Sprintf("G%d", i+1)
}

// inGroup is the letter of the group of an item, or "".
func (r *Result) inGroup(it Item) string {
	for i, x := range r.Groups {
		if x.ID == it.Group {
			return letter(i)
		}
	}
	return ""
}

// Package scan finds what is broken in a cluster right now, investigates one
// pod per broken workload, and ranks the results. It also lists risks.
package scan

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/recommend"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/together"
	"github.com/GlediLami/kubetective/pkg/api"
)

const (
	pageSize = 500
	parallel = 4
)

// Options bound a scan.
type Options struct {
	// Dynamic reads the Gateway API and cert-manager. Without it they are skipped.
	Dynamic   dynamic.Interface
	Namespace string // empty means every namespace
	// Fallback is scanned instead when Namespace is empty and this account may
	// not list pods in every namespace. When it is empty, that is an error.
	Fallback string
	Since    time.Duration // window for restarts, events and investigations
	Max      int           // most workloads to investigate
	NoLogs   bool          // do not read the log of the investigated pods
	Now      time.Time
	// State remembers what was reported before. With it, a scan investigates and
	// returns only what is new.
	State *State
	// CertPercent is how much of its life a certificate has left when it counts as
	// urgent. 0 is the default.
	CertPercent int
	// Custom decides which custom resources are not ready.
	Custom Conditions

	seen *seen // set by Run
}

// Item is one problem with its verdict: a broken workload, a failed update, or
// custom resources that are not ready for the same reason.
type Item struct {
	Type       string                   `json:"type"`
	Target     model.ResourceRef        `json:"target"`
	Pods       int                      `json:"pods_failing"`
	PodsTotal  int                      `json:"pods_total"`
	Symptom    string                   `json:"symptom"`
	Status     string                   `json:"status"`
	Severity   model.Severity           `json:"severity"`
	Confidence float64                  `json:"confidence,omitempty"`
	Category   model.HypothesisCategory `json:"category,omitempty"`
	Cause      string                   `json:"cause"`
	Dependents int                      `json:"dependents,omitempty"`
	Who        *model.Who               `json:"who,omitempty"`
	// Next is what to do now.
	Next  string `json:"next,omitempty"`
	Error string `json:"error,omitempty"`
	// Since is when an update or a custom resource began to fail.
	Since *time.Time `json:"since,omitempty"`
	// Affects are the updates or workloads that wait for this update.
	Affects []string `json:"affects,omitempty"`
	// AlsoFailing are updates and custom resources that fail because of this one.
	// They have no item of their own.
	AlsoFailing []string `json:"also_failing,omitempty"`
	// OtherFault is the second fault of a workload that waits for a ConfigMap or Secret
	// and is broken without that too.
	OtherFault string `json:"other_fault,omitempty"`
	// HookOf says which sync or release the failed object is a hook of.
	HookOf  string   `json:"hook_of,omitempty"`
	Objects *Objects `json:"objects,omitempty"` // for custom resources
	// Group is the id of the group in Result.Groups that this workload belongs to.
	Group string `json:"group,omitempty"`

	pod       model.ResourceRef
	node      string              // of the pod
	shared    *together.Cause     // what its verdict blames, if others can have the same
	serves    []string            // services through which others call it
	unread    []string            // what its investigation could not read
	noLog     string              // the cause without log text
	repeats   string              // it loses one pod after the other, and is ready in between
	ownLoop   string              // the same by its own limit, until something else stopped it
	slow      bool                // that happens only now and then
	back      *back               // it crashed, and is ready again
	nextNoLog string              // the next step without log text
	key       string              // in the state file, when it is not the target
	seen      []string            // keys of what this item explains
	names     []model.ResourceRef // what the message of an update names
	stands    []string            // all custom resources that this item stands for
}

// id is the key of an item in the state file.
func (it Item) id() string {
	if it.key != "" {
		return it.key
	}
	return it.Target.String()
}

// Result is a ranked scan.
type Result struct {
	Items []Item `json:"items"`
	// Groups say what several broken workloads have in common.
	Groups []Group `json:"groups"`
	// Risks are not broken yet, or are not a workload. They never count as items.
	Risks       []Risk `json:"risks"`
	PodsScanned int    `json:"pods_scanned"`
	// Skipped counts broken workloads beyond Options.Max.
	Skipped int `json:"skipped,omitempty"`
	// Restarted are workloads that crashed once and are fine since then. They are not
	// broken, so they are no items.
	Restarted []Item `json:"restarted,omitempty"`
	// TooEarly is what began to fail or to start a moment ago. Most of it passes, so
	// it is no item. While there is some, nobody can say that nothing is broken.
	TooEarly         []Item `json:"too_early,omitempty"`
	RestartedSkipped int    `json:"restarted_skipped,omitempty"`
	KnownRestarted   int    `json:"known_restarted,omitempty"`
	// Known counts broken workloads that an earlier scan reported (Options.State).
	Known int `json:"known,omitempty"`
	// KnownRisks counts risks that an earlier scan reported (Options.State).
	KnownRisks int `json:"known_risks,omitempty"`
	// CaughtUp counts what this scan marked as known without a report, because the
	// state file is from a version that did not look for it. A note says so.
	CaughtUp int `json:"caught_up,omitempty"`
	// Namespace is the one that was scanned. Empty means all of them.
	Namespace string `json:"namespace,omitempty"`
	// Notice says that the scan covers less than was asked for.
	Notice string `json:"notice,omitempty"`
	// Unchecked names the kinds that could not be read: this identity may not, or
	// the API server gave an error.
	Unchecked []string `json:"unchecked,omitempty"`
	// NotCovered names the areas that no scan looks at.
	NotCovered []string `json:"not_covered"`
	// Notes are no problems, such as updates that somebody suspended.
	Notes []string `json:"notes,omitempty"`
	// CustomResources says how many were read. It is nil when the cluster has none.
	CustomResources *CustomStats `json:"custom_resources,omitempty"`

	left map[string]int // items beyond Options.Max by type
	// badNodes ended pods whose work goes on elsewhere, and are not well yet.
	badNodes int
	now      time.Time
}

// Run scans the cluster. It only reads.
func Run(ctx context.Context, client kubernetes.Interface, inv api.Investigator, opt Options) (*Result, error) {
	ctx = collect.ShareLists(ctx)
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	if opt.Max <= 0 {
		opt.Max = 20
	}
	if opt.Since <= 0 {
		opt.Since = 30 * time.Minute
	}
	opt.seen = &seen{}
	pods, err := broken(ctx, client, opt)
	notice := ""
	if apierrors.IsForbidden(err) && opt.Namespace == "" && opt.Fallback != "" {
		opt.Namespace, opt.seen = opt.Fallback, &seen{}
		if pods, err = broken(ctx, client, opt); apierrors.IsForbidden(err) {
			return nil, fmt.Errorf("this account may not list pods in all namespaces, and not in namespace %s either. Name one that you may read: kubetective scan -n <namespace>. To see what is missing: kubetective doctor -n <namespace> (%w)", opt.Namespace, err)
		}
		notice = narrowedTo(opt.Namespace)
	}
	if apierrors.IsForbidden(err) {
		if opt.Namespace == "" {
			return nil, fmt.Errorf("this account may not list pods in all namespaces. Scan one namespace with kubetective scan -n <namespace>, or ask for the cluster role in deploy/rbac.yaml (%w)", err)
		}
		return nil, fmt.Errorf("this account may not list pods in namespace %s. Check the name and the context. To see what is missing: kubetective doctor -n %s (%w)", opt.Namespace, opt.Namespace, err)
	}
	if err != nil {
		return nil, err
	}
	items, total := pods.failing, pods.total
	if total == 0 && opt.Namespace != "" {
		// An empty list is also what a namespace that does not exist gives.
		if _, err := client.CoreV1().Namespaces().Get(ctx, opt.Namespace, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("namespace %s does not exist", opt.Namespace)
		}
	}
	more, fresh, unchecked, meta, err := withoutPods(ctx, client, opt, items)
	if err != nil {
		return nil, err
	}
	items = append(items, more...)
	risks, freshCerts, missed := findRisks(ctx, client, opt)
	res := &Result{PodsScanned: total, Unchecked: unchecked, Namespace: opt.Namespace, Notice: notice, NotCovered: NotCovered, left: map[string]int{}, now: opt.Now}
	res.uncheck(missed...)
	res.uncheck(pods.unchecked...)
	res.Notes, res.badNodes = pods.nodes, len(pods.trouble)
	others, err := lookBeyond(ctx, client, opt, items, meta, res)
	if err != nil {
		return nil, err
	}
	updates, custom := others.updates, others.custom
	all := slices.Clone(items) // the known ones too, for what they have in common
	res.addEarly(slices.Concat(others.early, pods.young, fresh, freshCerts), items, updates)
	res.addRestarted(pods.back, items, opt)
	if opt.State != nil {
		var note string
		if note, res.CaughtUp = opt.State.catchUp(updates, custom, risks, opt.Now); note != "" {
			res.Notes = append([]string{note}, res.Notes...)
		}
		known := [3]int{}
		items, known[0] = opt.State.fresh(items, opt.Now)
		updates, known[1] = opt.State.fresh(updates, opt.Now)
		custom, known[2] = opt.State.freshCustom(custom, opt.Now)
		res.Known = known[0] + known[1] + known[2]
	}
	var left []Item
	res.Items, left = cut(items, updates, opt.Max)
	res.skip(left)

	var wg sync.WaitGroup
	slots := make(chan struct{}, parallel)
	for _, it := range slices.Concat(pointers(res.Items), pointers(res.Restarted)) {
		wg.Add(1)
		go func(it *Item) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			diagnose(ctx, inv, it, opt)
		}(it)
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i := range res.Items {
		res.uncheck(res.Items[i].unread...)
	}
	for i := range res.Restarted {
		res.uncheck(res.Restarted[i].unread...)
	}
	all = append(all, res.moveBroken()...)
	all = opt.seen.starting(all, res.moveStarting())
	common := findGroups(ctx, client, opt, all, res.Items, res)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	res.Notes = append(res.Notes, oneStory(common, pods.trouble, pods.pressed)...)
	res.Notes = append(res.Notes, shareNode(slices.Concat(pointers(res.Items), pointers(res.Restarted)), common)...)
	res.Notes = append(res.Notes, restartsOnNode(opt, res.Restarted, common, res.Notes)...)
	res.Items = foldMissing(res.Items)
	broughtBy(common, res.Items)
	groups := customItems(foldNamed(res.Items, custom))
	n := min(len(groups), opt.Max)
	res.skip(groups[n:])
	res.Items = append(res.Items, groups[:n]...)
	rank(res.Items)
	res.linkGroups(common)
	res.addRisks(risks, opt)
	if opt.State != nil {
		opt.State.report(res.Items, opt.Now)
	}
	return res, nil
}

func pointers(items []Item) []*Item {
	out := make([]*Item, len(items))
	for i := range items {
		out[i] = &items[i]
	}
	return out
}

func (r *Result) skip(items []Item) {
	r.Skipped += len(items)
	for _, it := range items {
		r.left[it.Type]++
	}
}

// podScan is what the pods say.
type podScan struct {
	failing []Item // the widest failure first
	back    []Item // crashed, and ready again
	young   []Item // may still be starting
	total   int
	nodes   []string // a line for each node that restarted
	// trouble has a line for each node that ended pods and is not well yet, and pressed one
	// for each node that evicted pods of many workloads.
	trouble, pressed map[string]string
	unchecked        []string
}

// group is what the pods of one workload show.
type group struct {
	Item
	worst   int // symptom rank of the pod to investigate
	now     int // pods failing inside the window
	old     int // pods that failed before it
	healthy int
	back    []*back // pods that are ready again after a crash
	// revisions are those of its pods that did not fail.
	revisions []string
	young     *Item // a pod that had no time to start, or a Job that tries again
}

// see picks the pod to investigate: one that is down rather than one that is up
// again, and either rather than an old failure.
func (g *group) see(rank int, reason, pod string) {
	if rank > g.worst {
		g.worst, g.Symptom = rank, reason
		g.pod = model.ResourceRef{Kind: "pod", Namespace: g.Target.Namespace, Name: pod}
	}
}

// broken groups the unhealthy pods by workload.
func broken(ctx context.Context, client kubernetes.Interface, opt Options) (*podScan, error) {
	res := &podScan{}
	groups := map[string]*group{}
	down := downNodes{known: map[string]bool{}, now: opt.Now}
	lost := map[string][]k8scollect.LostPod{} // by node
	tries := jobTries{}
	stuck := map[string]*Item{} // deletions that do not finish, by workload
	pressed := pressure{}
	dead := map[string][]deadPod{} // pods in phase Failed, by workload
	live := map[string]bool{}      // workloads with a pod that did not end, also one on its way out
	var stopped []*corev1.Pod      // ended with 0, and only an event can say why
	for next := ""; ; {
		list, err := client.CoreV1().Pods(opt.Namespace).List(ctx, metav1.ListOptions{Limit: pageSize, Continue: next})
		if err != nil {
			return nil, fmt.Errorf("list pods: %w", err)
		}
		for i := range list.Items {
			p := &list.Items[i]
			res.total++
			if k8scollect.Overdue(p.DeletionTimestamp, opt.Now) {
				w := k8scollect.WorkloadOf(p)
				if stuck[w.String()] == nil {
					stuck[w.String()] = &Item{Type: TypeWorkload, Target: w, Symptom: "Terminating", pod: model.ResourceRef{Kind: "pod", Namespace: p.Namespace, Name: p.Name}}
				}
				stuck[w.String()].Pods++
				stuck[w.String()].PodsTotal++
			}
			if p.Status.Phase != corev1.PodFailed && p.Status.Phase != corev1.PodSucceeded {
				live[k8scollect.WorkloadOf(p).String()] = true
			}
			if p.DeletionTimestamp != nil {
				continue // on its way out: neither a failure nor a sign of health
			}
			if l, ok := k8scollect.LostOf(p, opt.Now.Add(-opt.Since)); ok && p.Spec.NodeName != "" {
				lost[p.Spec.NodeName] = append(lost[p.Spec.NodeName], l)
			}
			w := k8scollect.WorkloadOf(p)
			g := groups[w.String()]
			if g == nil {
				g = &group{Item: Item{Type: TypeWorkload, Target: w}}
				groups[w.String()] = g
			}
			tries.see(p, opt.Now)
			if k8scollect.NeverDone(p) {
				stopped = append(stopped, p)
				continue
			}
			if p.Status.Phase == corev1.PodSucceeded {
				g.healthy++
				continue
			}
			reason, old := problem(p, opt)
			if strings.HasPrefix(reason, startingAt) && down.has(ctx, client, p.Spec.NodeName) {
				reason = strings.TrimPrefix(reason, startingAt) // its node stopped it, and it does not start there
			}
			if p.Status.Phase == corev1.PodFailed {
				dead[w.String()] = append(dead[w.String()], deadPodOf(p, w, reason, old))
				pressed.see(w, p, opt)
				continue
			}
			var again *back
			if reason == "" {
				again = cameBack(p, opt)
			}
			if !old {
				opt.seen.pod(factOf(p, w), reason, again != nil)
			}
			g.revisions = append(g.revisions, k8scollect.RevisionHash(p))
			rank := 3
			switch {
			case strings.HasPrefix(reason, startingAt):
				if g.young == nil {
					it := earlyPod(w, p, reason, opt.Now)
					g.young = &it
				}
				g.healthy++
				g.PodsTotal++
				continue
			case reason == "":
				if again != nil {
					g.back = append(g.back, again)
				}
				g.healthy++
				g.PodsTotal++
				continue
			case strings.HasPrefix(reason, restarted):
				rank = 2
			}
			g.now++
			g.PodsTotal++
			g.see(rank, reason, p.Name)
		}
		if next = list.Continue; next == "" {
			break
		}
	}
	if len(stopped) > 0 {
		events, _ := eventsAbout(ctx, client, opt, k8scollect.ReasonEvicted) // lostByController says when that is refused
		for _, p := range stopped {
			w := k8scollect.WorkloadOf(p)
			q := k8scollect.AsEvicted(p, events)
			if q == p {
				groups[w.String()].healthy++
				continue
			}
			reason, old := problem(q, opt)
			dead[w.String()] = append(dead[w.String()], deadPodOf(q, w, reason, old))
			pressed.see(w, q, opt)
		}
	}
	after := controllers{ctx, client, opt.Namespace, tries, live}
	ended := map[string][]string{} // workloads that are fine again, by the node that ended their pod
	for k, pods := range dead {
		g := groups[k]
		var done, again []deadPod
		// The latest one has the most to say, such as its events.
		slices.SortStableFunc(pods, func(a, b deadPod) int { return b.at.Compare(a.at) })
		g.ownLoop = ownLoop(g.Target, pods, opt.Now)
		for _, d := range pods {
			switch f := after.fate(g.Target, d); {
			case f == replaced:
				done = append(done, d)
			case f == over:
				g.ownLoop = ""
				if d.node != "" {
					ended[d.node] = append(ended[d.node], k)
				}
			case f == triesAgain:
				opt.seen.pod(d.fact, startingAt+d.reason, false)
				again = append(again, d)
			case d.old && f != inVain:
				g.old++
				g.see(1, d.reason, d.name)
			default:
				opt.seen.pod(d.fact, d.reason, false)
				g.now++
				g.PodsTotal++
				g.see(3, d.reason, d.name)
			}
		}
		if g.ownLoop != "" {
			opt.seen.losing(k)
		}
		if len(again) > 0 && g.young == nil {
			it := earlyJob(g.Target, again[len(again)-1], opt.Now)
			g.young = &it
		}
		if pods, l := keepsFailing(g, done, opt.Now); len(pods) > 0 {
			g.lose(l)
			g.now += len(pods)
			g.PodsTotal += len(pods)
			g.see(3, pods[0].reason, pods[0].name)
			for _, d := range pods {
				opt.seen.pod(d.fact, d.reason, false)
			}
			opt.seen.losing(k)
		}
		for _, d := range done {
			if d.node != "" && g.now == 0 {
				ended[d.node] = append(ended[d.node], k)
			}
		}
	}
	if !lostByController(after, groups, pressed, opt) {
		res.unchecked = append(res.unchecked, "events")
	}
	var refused bool
	if res.trouble, refused = stillTroubled(ctx, client, ended, pressed); refused || down.refused {
		res.unchecked = append(res.unchecked, "nodes")
	}
	restarts, refused := nodeRestarts(ctx, client, lost)
	if refused {
		res.unchecked = append(res.unchecked, "nodes")
	}
	out := []Item{} // never null in JSON
	for _, g := range groups {
		if g.young != nil && g.now == 0 {
			g.young.PodsTotal = g.PodsTotal
			res.young = append(res.young, *g.young)
		}
		// Evicted and failed pods stay in the API long after their workload
		// recovered. That is litter, not an incident, and it does not make a
		// current failure wider.
		switch {
		case g.now > 0:
			g.Pods = g.now
		case g.old > 0 && g.healthy == 0:
			g.Pods, g.PodsTotal = g.old, g.old
		case len(g.back) > 0 && stuck[g.Target.String()] == nil:
			if it, ok := backItem(g.Item, g.back, restarts); ok {
				res.back = append(res.back, it)
			}
			continue
		default:
			continue
		}
		delete(stuck, g.Target.String())
		out = append(out, g.Item)
	}
	for _, it := range stuck {
		out = append(out, *it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pods != out[j].Pods {
			return out[i].Pods > out[j].Pods
		}
		return out[i].Target.String() < out[j].Target.String()
	})
	sort.Slice(res.back, func(i, j int) bool {
		a, b := res.back[i], res.back[j]
		if a.back.State != b.back.State {
			return a.back.State > b.back.State
		}
		return a.Target.String() < b.Target.String()
	})
	if opt.seen != nil {
		opt.seen.restarts = restarts
	}
	for _, n := range slices.Sorted(maps.Keys(restarts)) {
		if len(restarts[n].took) > 0 {
			res.nodes = append(res.nodes, restarts[n].note(n, opt.Now))
		}
	}
	res.pressed = pressed.notes(opt.Now)
	res.failing = out
	return res, nil
}

// restarted starts the symptom of a pod that crashed and is not back for long enough.
const restarted = "restarted: "

// problem names what is wrong with a pod. old is set when it failed before the
// scan window.
func problem(p *corev1.Pod, opt Options) (reason string, old bool) {
	start := opt.Now.Add(-opt.Since)
	reason = k8scollect.PodProblem(p)
	if p.Status.Phase == corev1.PodFailed {
		return reason, k8scollect.FailedAt(p).Before(start)
	}
	if (reason == "Pending" || reason == "NotReady") && opt.Now.Sub(since(p)) < analyze.StartupGrace*time.Second || reason == "NotReady" && k8scollect.StillStarting(p, opt.Now) {
		reason = startingAt + reason
	}
	if reason != "" && !strings.HasPrefix(reason, startingAt) {
		return reason, false
	}
	// Up or starting again, after a crash inside the window.
	for _, s := range p.Status.ContainerStatuses {
		if b := backOf(p, s, opt); b != nil && b.State == analyze.NotBack {
			return restarted + b.why(), false
		}
	}
	return reason, false
}

// since is when the pod started to be not ready.
func since(p *corev1.Pod) time.Time {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && !c.LastTransitionTime.IsZero() {
			return c.LastTransitionTime.Time
		}
	}
	return p.CreationTimestamp.Time
}

func diagnose(ctx context.Context, inv api.Investigator, it *Item, opt Options) {
	var res *api.InvestigationResult
	defer func() {
		if it.back != nil {
			it.inPast(res)
		}
	}()
	it.Severity, it.Status = model.SevHigh, model.StatusUnknown
	it.Cause = "unknown (" + it.Symptom + ")"
	var err error
	res, err = inv.Investigate(ctx, &api.InvestigationRequest{
		Target: it.pod,
		Window: api.Window{Start: opt.Now.Add(-opt.Since), End: opt.Now},
		// The log line can decide between two causes, so without it a scan and
		// an investigation of the same workload disagree.
		Scope: api.ScopeOptions{Logs: !opt.NoLogs},
	})
	if err != nil {
		it.Error = err.Error()
		return
	}
	defer func() {
		if it.Next != "" && it.nextNoLog == "" {
			it.nextNoLog = it.Next
		}
	}()
	it.Dependents, it.Who, it.node, it.shared = len(res.Dependents), res.Who, nodeOf(res, it.pod), together.Of(res)
	for _, d := range res.Dependents {
		it.serves = append(it.serves, it.Target.Namespace+"/"+d.Service)
	}
	for _, g := range res.EvidenceGaps {
		if (g.Category == model.GapPermission || g.Category == model.GapReadFailed) && g.Expected != "" {
			it.unread = append(it.unread, g.Expected)
		}
	}
	if res.Incident.Status == analyze.StatusStarting {
		it.Status, it.Cause = analyze.StatusStarting, tooEarlyText+". "+res.Incident.Note
	}
	if top := score.Top(res.Hypotheses); top != nil {
		it.Status, it.Severity = res.Incident.Status, res.Incident.Severity
		it.Confidence, it.Category = top.Score.Score, top.Category
		it.Cause, it.noLog = redact.Scrub(top.Claim), redact.Scrub(top.WithoutLog())
		it.setNext(res, top)
		it.OtherFault = otherFault(res.Hypotheses, top)
	}
	if it.slow {
		it.Severity = model.SevWarning
	}
	if it.ownLoop != "" && (it.Category == model.CatNodeDown || it.Category == model.CatNode && !analyze.BlamesConsumer(it.Cause)) && !analyze.Repeats(it.Cause) {
		it.Cause += ". " + it.ownLoop
		if it.noLog != "" {
			it.noLog += ". " + it.ownLoop
		}
	}
	if it.repeats != "" && !analyze.Repeats(it.Cause) {
		it.Cause += ". " + it.repeats
		if it.noLog != "" {
			it.noLog += ". " + it.repeats
		}
	}
}

// otherFaults are causes that do not go away when a missing ConfigMap or Secret is made,
// and that do not bring it.
var otherFaults = []model.HypothesisCategory{
	model.CatCrashLoop, model.CatMemory, model.CatImage, model.CatInit, model.CatUpstream, model.CatStorage, model.CatPVC, model.CatDNS,
}

func otherFault(all []model.Hypothesis, top *model.Hypothesis) string {
	missing := []model.HypothesisCategory{model.CatMissingConfig, model.CatMissingSecret}
	want := missing
	if slices.Contains(missing, top.Category) {
		want = otherFaults
	} else if !slices.Contains(otherFaults, top.Category) {
		return ""
	}
	for i := range all {
		if h := &all[i]; h.ID != top.ID && h.Score != nil && h.Score.Score >= together.MinScore && slices.Contains(want, h.Category) {
			return redact.Scrub(h.WithoutLog())
		}
	}
	return ""
}

var severityRank = map[model.Severity]int{model.SevCritical: 3, model.SevHigh: 2, model.SevWarning: 1}

// rank puts first what to fix first. A workload that fails because of another
// one goes below it: fixing the other one fixes both. So does an update that waits
// for another update.
func rank(items []Item) {
	waits := func(it Item) bool { return it.Category == model.CatUpstream || it.Category == model.CatUpdateWaiting }
	width := func(it Item) int {
		n := it.Pods + it.Dependents + len(it.Affects)
		if it.Objects != nil {
			n += it.Objects.Count
		}
		return n
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if x, y := waits(a), waits(b); x != y {
			return y
		}
		if x, y := severityRank[a.Severity], severityRank[b.Severity]; x != y {
			return x > y
		}
		if x, y := width(a), width(b); x != y {
			return x > y
		}
		if a.Confidence != b.Confidence {
			return a.Confidence > b.Confidence
		}
		return a.Target.String() < b.Target.String()
	})
}

// Shared is the result for a place that others can read, see model.Who.Shared.
func (r *Result) Shared() *Result {
	out := *r
	out.Items = append([]Item{}, r.Items...)
	for i := range out.Items {
		out.Items[i].Who = out.Items[i].Who.Shared()
	}
	out.Groups = slices.Clone(r.Groups)
	for i := range out.Groups {
		out.Groups[i].Who = out.Groups[i].Who.Shared()
	}
	out.Restarted = slices.Clone(r.Restarted)
	for i := range out.Restarted {
		out.Restarted[i].Who = out.Restarted[i].Who.Shared()
	}
	return &out
}

// WithoutLogs is the same result with causes that have no log text in them.
func (r *Result) WithoutLogs() *Result {
	out := *r
	out.Items = slices.Clone(r.Items)
	for i := range out.Items {
		if it := &out.Items[i]; it.noLog != "" {
			it.Cause, it.Next = it.noLog, it.nextNoLog
		}
	}
	out.Restarted = slices.Clone(r.Restarted)
	for i := range out.Restarted {
		it := &out.Restarted[i]
		it.Cause, it.Next = it.noLog, it.nextNoLog
	}
	return &out
}

// Text writes the ranking for a terminal. Operators write reasons and messages, so
// nothing in it can be what a terminal acts on.
func (r *Result) Text(w io.Writer) {
	var b strings.Builder
	r.text(&b)
	_, _ = io.WriteString(w, report.Visible(b.String()))
}

func (r *Result) text(w io.Writer) {
	r.head(w, "%s\n")
	if len(r.Items) == 0 {
		fmt.Fprintln(w, r.quiet())
		r.tooEarly(w)
		r.restarted(w)
		r.risks(w)
		r.notes(w)
		return
	}
	fmt.Fprintf(w, "%s, %d pods checked\n", r.heading(), r.PodsScanned)
	r.groups(w)
	for i, it := range r.Items {
		fmt.Fprintf(w, "\n%2d. %-8s %s%s\n", i+1, it.Severity, it.Target, it.pods("  (%d/%d pods failing)"))
		fmt.Fprintf(w, "    %s\n", it.line())
		for _, l := range it.context(r.now) {
			fmt.Fprintf(w, "    %s\n", l)
		}
		if s := it.who(); s != "" {
			if o := it.Who.OwnerText(); o != "" {
				s += ", " + o
			}
			fmt.Fprintf(w, "    who acts: %s\n", s)
		}
		if s := r.inGroup(it); s != "" {
			fmt.Fprintf(w, "    belongs to: %s\n", s)
		}
		if it.Dependents > 0 {
			fmt.Fprintf(w, "    %d workload(s) call it\n", it.Dependents)
		}
		if it.Next != "" {
			fmt.Fprintf(w, "    next: %s\n", oneLine(it.Next))
		}
		fmt.Fprintf(w, "    details: %s\n", it.command())
	}
	if r.Skipped > 0 {
		fmt.Fprintf(w, "\n%d more not investigated (raise --max)\n", r.Skipped)
	}
	if r.Known > 0 {
		fmt.Fprintf(w, "\n%d known problem(s) not shown\n", r.Known)
	}
	if len(r.Risks)+r.KnownRisks+len(r.Restarted)+len(r.TooEarly) == 0 {
		fmt.Fprintln(w)
	}
	r.tooEarly(w)
	r.restarted(w)
	r.risks(w)
	r.notes(w)
}

// heading counts the problems, by type when there is more than one.
func (r *Result) heading() string {
	n := map[string]int{}
	for k, v := range r.left {
		n[k] = v
	}
	for _, it := range r.Items {
		n[it.Type]++
	}
	var parts []string
	for _, t := range []struct{ name, text string }{
		{TypeWorkload, "broken workload(s)"}, {TypeUpdate, "failed update(s)"}, {TypeCustom, "kind(s) of custom resources that are not ready"},
	} {
		if n[t.name] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n[t.name], t.text))
		}
	}
	if len(parts) == 1 && n[TypeWorkload] > 0 {
		return fmt.Sprintf("%d %sbroken workload(s)", n[TypeWorkload], r.fresh())
	}
	return fmt.Sprintf("%d %sproblem(s): %s", len(r.Items)+r.Skipped, r.fresh(), strings.Join(parts, ", "))
}

// context is what a reader needs besides the cause: how long, and what else
// hangs on it.
func (it Item) context(now time.Time) []string {
	var out []string
	if it.Since != nil {
		s := fmt.Sprintf("since %s (%s)", it.Since.Format("2006-01-02 15:04 UTC"), analyze.Age(now.Sub(*it.Since)))
		if it.Objects != nil && it.Objects.Count > 1 {
			s = "the first one " + s
		}
		out = append(out, s)
	}
	if o := it.Objects; o != nil && o.Count > 1 {
		out = append(out, "such as "+strings.Join(o.Examples, ", "))
	}
	if it.HookOf != "" {
		out = append(out, "it is the "+it.HookOf+", so that update failed")
	}
	if len(it.Affects) > 0 {
		out = append(out, "holds back: "+some(it.Affects, maxExamples))
	}
	if it.OtherFault != "" {
		out = append(out, "it has another fault too: "+oneLine(it.OtherFault))
	}
	if len(it.AlsoFailing) > 0 {
		out = append(out, "also failing because of it: "+some(it.AlsoFailing, maxExamples))
	}
	return out
}

// fresh is the word that tells a reader the list is not everything.
func (r *Result) fresh() string {
	if r.Known > 0 {
		return "new "
	}
	return ""
}

// pods formats the pod counts, or nothing for a problem without pods.
func (it Item) pods(format string) string {
	if it.PodsTotal == 0 {
		return ""
	}
	if it.repeats != "" {
		return strings.Replace(fmt.Sprintf(format, it.Pods, it.PodsTotal), "pods failing", "pods failed, ready for now", 1)
	}
	return fmt.Sprintf(format, it.Pods, it.PodsTotal)
}

func (it Item) line() string {
	if it.Error != "" {
		return "could not be investigated: " + it.Error
	}
	cause := oneLine(it.Cause)
	if it.Confidence > 0 {
		return fmt.Sprintf("%s (%.0f%%)", cause, it.Confidence*100)
	}
	return cause
}

// oneLine takes out line breaks, because one could look like the next item.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// who is who has to act, in a few words, or "" when the investigation failed.
func (it Item) who() string {
	if it.Who == nil {
		return ""
	}
	return it.Who.Label()
}

func (it Item) command() string {
	t := it.Target
	if it.Type == TypeUpdate {
		return recommend.Command(t)
	}
	if it.Objects != nil {
		cmd := "kubectl describe " + it.Objects.Kind + " " + t.Name
		if t.Namespace != "" {
			cmd += " -n " + t.Namespace
		}
		return cmd
	}
	switch t.Kind {
	case "pod", "deployment", "statefulset", "daemonset", "job", "cronjob", "service", "ingress", "httproute", "gateway", "certificate", "hpa":
	case "namespace":
		return "kubetective investigate namespace/" + t.Name
	default: // replica sets and custom controllers are investigated through a pod
		t = it.pod
	}
	return fmt.Sprintf("kubetective investigate %s/%s -n %s", t.Kind, t.Name, t.Namespace)
}

// Markdown writes the ranking as a table. esc must make a string safe for a
// table cell.
func (r *Result) Markdown(w io.Writer, esc func(string) string) {
	var b strings.Builder
	r.markdown(&b, esc)
	_, _ = io.WriteString(w, report.Visible(b.String()))
}

func (r *Result) markdown(w io.Writer, esc func(string) string) {
	r.head(w, "**%s.**\n\n")
	if len(r.Items) == 0 {
		s := r.quiet()
		fmt.Fprintf(w, "%s.\n\n", strings.ToUpper(s[:1])+s[1:])
		r.mdTooEarly(w, esc)
		r.mdRestarted(w, esc)
		r.mdRisks(w, esc)
		r.mdNotes(w)
		return
	}
	fmt.Fprintf(w, "## %s\n\n", r.heading())
	r.mdGroups(w, esc)
	fmt.Fprint(w, "| # | Workload | Severity | Pods failing | Cause | Who acts | Next |\n|---|---|---|---|---|---|---|\n")
	for i, it := range r.Items {
		cause := it.line()
		if c := it.context(r.now); len(c) > 0 {
			cause += ". " + sentences(c)
		}
		if s := r.inGroup(it); s != "" {
			cause += ". Belongs to " + s
		}
		fmt.Fprintf(w, "| %d | %s | %s | %s | %s | %s | %s |\n", i+1, esc(it.Target.String()), it.Severity, it.pods("%d/%d"), esc(cause), esc(it.who()), esc(oneLine(it.Next)))
	}
	if r.Skipped > 0 {
		fmt.Fprintf(w, "\n%d more not investigated.\n", r.Skipped)
	}
	fmt.Fprintln(w)
	r.mdTooEarly(w, esc)
	r.mdRestarted(w, esc)
	r.mdRisks(w, esc)
	r.mdNotes(w)
}

func sentences(parts []string) string {
	for i, p := range parts {
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	return strings.Join(parts, ". ")
}

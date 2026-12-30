// Package changes lists what changed in a cluster in a time window. It is a list
// and no verdict: that something changed before a failure does not make it the
// cause. Everything comes from objects and events that can be read without a
// history of our own, so the list has holes. NotVisible names them.
package changes

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/pager"

	"github.com/GlediLami/kubetective/internal/redact"
)

// The kinds of a change.
const (
	KindRollout  = "rollout"
	KindSync     = "sync" // Flux and Argo CD
	KindScale    = "scale"
	KindNode     = "node"
	KindWorkload = "workload" // created, edited or gone
	KindPolicy   = "policy"   // webhooks, network policies, quotas
	KindCRD      = "crd"
)

// Where the time of a change comes from.
const (
	FromCreation = "creation-time"
	FromEvent    = "event"
	FromStatus   = "status"
	FromManager  = "managed-fields"
)

const (
	// DefaultSince is the window without a wish.
	DefaultSince = 3 * time.Hour
	// DefaultAround is how far a list around a time reaches to both sides.
	DefaultAround = time.Hour
	// MaxSince is the longest window. Older ReplicaSets are mostly gone.
	MaxSince = 30 * 24 * time.Hour
	// DefaultLimit and MaxLimit are the changes on one page.
	DefaultLimit = 50
	MaxLimit     = 500
	pageSize     = 500
	// maxObjects is how many objects of one kind are read.
	maxObjects = 20000
	maxText    = 400
	maxUndated = 50
)

// NotVisible are the holes in every list.
var NotVisible = []string{
	"events live about one hour, and Kubernetes combines or drops them when an object has many, so scaling by hand, cordons and deletions before that can be missing",
	"changes of the values in ConfigMaps and Secrets are never read",
	"an update that leaves no new version, no event and no time is invisible, and so is an earlier one when the same manager changed the object again",
	"a deletion is only seen when an event names it",
	"Helm releases without Flux or Argo CD are not named, only the new versions of their workloads",
	"a workload keeps only its last versions, and Flux and Argo CD keep only their last syncs, so older ones can be missing",
	"a version keeps only its last number, so of several rollbacks to the same version only the last one is seen",
	"a scaling by hand during a rollout looks like a part of it. It is only shown when a field manager proves it",
	"between two versions, images, CPU and memory, variables, commands, probes, ports, volumes, container security, scheduling rules and the service account are compared. Other fields are not named",
	"of a node, only joining, leaving, restarts and cordons are read, not its labels, its other taints or its version",
	"other kinds are not read, such as Services, Ingresses, Jobs, CronJobs, PodDisruptionBudgets, RBAC, volumes, limit ranges, admission policies and namespaces",
}

// Change is one line of the list.
type Change struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"`
	Object string    `json:"object"` // kind/namespace/name
	Text   string    `json:"text"`
	// By is the field manager, which is a tool and seldom a person.
	By     string `json:"by,omitempty"`
	Source string `json:"source"`
	// Hint is set when the time or the kind of change is not certain.
	Hint bool `json:"hint,omitempty"`
}

// Undated is a change whose time is not known. It is not one of the changes, and
// it can be older than the window.
type Undated struct {
	Object string `json:"object"`
	Text   string `json:"text"`
	// After and Before are the limits that are known.
	After  *time.Time `json:"after,omitempty"`
	Before *time.Time `json:"before,omitempty"`
}

// Options configure a list.
type Options struct {
	Dynamic   dynamic.Interface // nil leaves out Flux, Argo CD and CRDs
	Namespace string            // empty means all, with nodes and other cluster objects
	// Fallback is the namespace to list when the account may not read all.
	Fallback string
	Since    time.Duration
	// Around puts the window around a time and sorts from old to new.
	Around time.Time
	Limit  int
	Page   string // the cursor of the next page
	Now    time.Time
}

// Result is one page of the list.
type Result struct {
	From      time.Time  `json:"from"`
	To        time.Time  `json:"to"`
	Around    *time.Time `json:"around,omitempty"`
	Namespace string     `json:"namespace,omitempty"`
	Order     string     `json:"order"`   // newest-first | oldest-first
	Changes   []Change   `json:"changes"` // never null
	Total     int        `json:"total"`
	Offset    int        `json:"offset"`
	// Next is the cursor for the next page, or empty.
	Next string `json:"next,omitempty"`
	// Undated is the same on every page.
	Undated []Undated `json:"undated,omitempty"`
	// Notice is set when only one namespace was read against the wish.
	Notice string `json:"notice,omitempty"`
	// Unchecked are kinds that could not be read, Limits those that were too many.
	Unchecked  []string `json:"unchecked,omitempty"`
	Limits     []string `json:"limits,omitempty"`
	NotVisible []string `json:"not_visible"`
}

// run is one collection.
type run struct {
	client   kubernetes.Interface
	opt      Options
	from, to time.Time
	res      *Result
	list     []Change
}

// List reads the changes. It only reads.
func List(ctx context.Context, client kubernetes.Interface, opt Options) (*Result, error) {
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	cur, err := window(&opt)
	if err != nil {
		return nil, err
	}
	r := &run{client: client, opt: opt, from: cur.From, to: cur.To, res: &Result{From: cur.From.UTC(), To: cur.To.UTC(), Order: "newest-first", NotVisible: NotVisible, Changes: []Change{}}}
	if !cur.Around.IsZero() {
		at := cur.Around.UTC()
		r.res.Around, r.res.Order = &at, "oldest-first"
	}
	if err := r.collect(ctx); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.res.Namespace = r.opt.Namespace
	slices.SortStableFunc(r.list, func(a, b Change) int {
		c := b.At.Compare(a.At)
		if r.res.Around != nil {
			c = -c
		}
		return cmp.Or(c, cmp.Compare(a.Object, b.Object), cmp.Compare(a.Text, b.Text))
	})
	r.sortUndated()
	r.res.Total = len(r.list)
	r.res.Offset = min(cur.Offset, len(r.list))
	end := min(r.res.Offset+opt.Limit, len(r.list))
	r.res.Changes = append(r.res.Changes, r.list[r.res.Offset:end]...)
	if end < len(r.list) {
		cur.Offset, cur.Namespace = end, r.opt.Namespace
		r.res.Next = cur.String()
	}
	return r.res, nil
}

func (r *run) sortUndated() {
	list := r.res.Undated
	slices.SortFunc(list, func(a, b Undated) int { return cmp.Compare(a.Object, b.Object) })
	if len(list) > maxUndated {
		r.res.Limits = append(r.res.Limits, fmt.Sprintf("%d of %d changes without a time are named", maxUndated, len(list)))
		r.res.Undated = list[:maxUndated]
	}
}

func (r *run) collect(ctx context.Context) error {
	// The events come first. An object that is not there later was deleted, and
	// not only made in between.
	ev := r.events(ctx)
	deps, err := r.deployments(ctx)
	if apierrors.IsForbidden(err) && r.opt.Namespace == "" && r.opt.Fallback != "" {
		r.opt.Namespace = r.opt.Fallback
		r.res.Notice = fmt.Sprintf("only namespace %s was read, because this account may not read all namespaces. Changes elsewhere are not visible", r.opt.Namespace)
		r.res.Unchecked, r.res.Limits = nil, nil
		ev = r.events(ctx)
		deps, err = r.deployments(ctx)
	}
	if apierrors.IsForbidden(err) && r.opt.Namespace != "" {
		// One kind can be missing in a role. The others still say something.
		r.uncheck("deployments")
	} else if apierrors.IsForbidden(err) {
		return fmt.Errorf("this account may not list deployments in all namespaces. Name one: kubetective changes -n <namespace> (%w)", err)
	} else if err != nil {
		return err
	}
	if len(deps.seen) == 0 && r.opt.Namespace != "" {
		if _, err := r.client.CoreV1().Namespaces().Get(ctx, r.opt.Namespace, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return fmt.Errorf("namespace %s does not exist", r.opt.Namespace)
		} else if err != nil {
			r.uncheck("whether namespace " + r.opt.Namespace + " exists")
		}
	}
	r.autoscalers(ctx, ev)
	r.rollouts(ctx, deps, ev)
	r.revisions(ctx, ev)
	r.syncs(ctx)
	r.policies(ctx)
	if r.opt.Namespace == "" {
		r.nodes(ctx, ev)
		r.clusterPolicies(ctx)
	}
	r.gone(deps, ev)
	return nil
}

func (r *run) in(t time.Time) bool { return !t.IsZero() && !t.Before(r.from) && !t.After(r.to) }

// add keeps a change of the window. Its text comes from the cluster.
func (r *run) add(c Change) {
	if !r.in(c.At) {
		return
	}
	c.At, c.Text, c.By = c.At.UTC(), short(redact.Scrub(c.Text)), short(redact.Scrub(c.By))
	r.list = append(r.list, c)
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if x := []rune(s); len(x) > maxText {
		return string(x[:maxText-1]) + "…"
	}
	return s
}

func (r *run) uncheck(what string) {
	if !slices.Contains(r.res.Unchecked, what) {
		r.res.Unchecked = append(r.res.Unchecked, what)
	}
}

// each reads a kind page by page. It notes a refusal and a limit, and reports
// whether everything was read.
func (r *run) each(ctx context.Context, name string, list func(context.Context, metav1.ListOptions) (runtime.Object, error), do func(runtime.Object)) (bool, error) {
	n := 0
	p := pager.New(list)
	p.PageSize = pageSize
	p.PageBufferSize = 0
	errMany := fmt.Errorf("too many")
	err := p.EachListItem(ctx, metav1.ListOptions{}, func(o runtime.Object) error {
		if n++; n > maxObjects {
			return errMany
		}
		do(o)
		return nil
	})
	if n > maxObjects {
		r.res.Limits = append(r.res.Limits, fmt.Sprintf("only the first %d %s were read", maxObjects, name))
		return false, nil
	}
	return err == nil, err
}

// eachOr is each for a kind that the list can do without.
func (r *run) eachOr(ctx context.Context, name string, list func(context.Context, metav1.ListOptions) (runtime.Object, error), do func(runtime.Object)) bool {
	all, err := r.each(ctx, name, list, do)
	if err != nil && ctx.Err() == nil {
		r.uncheck(name)
	}
	return all
}

func ref(kind string, o metav1.Object) string {
	if o.GetNamespace() == "" {
		return kind + "/" + o.GetName()
	}
	return kind + "/" + o.GetNamespace() + "/" + o.GetName()
}

func eventTime(ev *corev1.Event) time.Time {
	switch {
	case ev.Series != nil && !ev.Series.LastObservedTime.IsZero():
		return ev.Series.LastObservedTime.Time
	case !ev.LastTimestamp.IsZero():
		return ev.LastTimestamp.Time
	case !ev.EventTime.IsZero():
		return ev.EventTime.Time
	}
	return ev.CreationTimestamp.Time
}

// noise are the managers that write by themselves all the time. What they do to
// an object is no change that somebody made.
var noise = []string{"kube-controller-manager", "kube-scheduler", "kubelet", "kube-apiserver", "k3s", "cloud-controller-manager"}

// edits are the last times that managers changed something else than the status.
// The object keeps only the newest time of each manager, and not what changed.
func edits(o metav1.Object) (out []metav1.ManagedFieldsEntry) {
	for _, f := range o.GetManagedFields() {
		if f.Time == nil || f.Subresource == "status" || slices.Contains(noise, f.Manager) {
			continue
		}
		// The API server sets this time when it makes the object.
		if f.Time.Sub(o.GetCreationTimestamp().Time).Abs() < 2*time.Second {
			continue
		}
		out = append(out, f)
	}
	return out
}

// object adds the creation and the edits of an object without versions.
func (r *run) object(kind, name string, o metav1.Object, detail string) {
	text := "created"
	if detail != "" {
		text += ": " + detail
	}
	r.add(Change{At: o.GetCreationTimestamp().Time, Kind: kind, Object: ref(name, o), Text: text, By: creator(o), Source: FromCreation})
	r.edited(kind, name, o)
}

// edited adds the edits, except those at the time of a rollout or a scale event,
// which say more. A manager that owns nothing of these did something else.
func (r *run) edited(kind, name string, o metav1.Object, known ...time.Time) {
	for _, f := range edits(o) {
		said := hasField(f, "f:spec", "f:template") || hasField(f, "f:spec", "f:replicas")
		if said && slices.ContainsFunc(known, func(t time.Time) bool { return f.Time.Sub(t).Abs() < rolloutSlack }) {
			continue
		}
		text := "edited, and what changed is not recorded"
		k := kind
		if f.Subresource == "scale" {
			text, k = "scaled through the API, and the numbers are not recorded", KindScale
		}
		r.add(Change{At: f.Time.Time, Kind: k, Object: ref(name, o), Text: text, By: f.Manager, Source: FromManager, Hint: true})
	}
}

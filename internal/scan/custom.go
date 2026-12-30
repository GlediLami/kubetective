package scan

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

const (
	customParallel = 8
	customBudget   = 20 * time.Second
	maxExamples    = 5
)

// Limits of one scan. They are variables for the tests.
var (
	maxPerKind = 2000
	maxCustom  = 10000
)

// coveredKinds are read by another part of the scan, or belong to an object that
// is. An app or a release has more than its conditions, and a request for a
// certificate fails together with its Certificate.
var coveredKinds = []string{
	"*.gateway.networking.k8s.io", "certificates.cert-manager.io", "certificaterequests.cert-manager.io", "orders.acme.cert-manager.io", "challenges.acme.cert-manager.io",
	"kustomizations.kustomize.toolkit.fluxcd.io", "helmreleases.helm.toolkit.fluxcd.io", "*.source.toolkit.fluxcd.io",
	"applications.argoproj.io",
}

// noisyKinds have one object for each pod, node or report, and no state that an
// operator has to bring about.
var noisyKinds = []string{
	"*.metrics.k8s.io", "*.cilium.io", "*.projectcalico.org", "*.crd.projectcalico.org", "*.wgpolicyk8s.io", "*.aquasecurity.github.io", "*.reports.kyverno.io",
	"*.apiextensions.k8s.io", "*.apiregistration.k8s.io",
}

// customSet is what a scan learned from the custom resources.
type customSet struct {
	faults []customFault
	stats  CustomStats
	missed []string
}

// CustomStats say how far the look at custom resources went.
type CustomStats struct {
	Kinds   int `json:"kinds"`
	Objects int `json:"objects"`
	// NotAllowed are the kinds that this account may not list.
	NotAllowed []string `json:"not_allowed,omitempty"`
	// Limits say in words which limit stopped the scan early.
	Limits []string `json:"limits,omitempty"`
}

// objectID names a custom resource. The group is part of it: two operators can
// both have a Cluster.
type objectID struct{ group, kind, namespace, name string }

func (o objectID) ref() model.ResourceRef {
	return model.ResourceRef{Kind: strings.ToLower(o.kind), Namespace: o.namespace, Name: o.name}
}

type customFault struct {
	fault
	id   objectID
	kind string // plural.group
	born time.Time
	// young is set while it may still pass.
	young bool
	// also are the updates that wait for it, with their state keys.
	also, alsoKeys []string
}

type customObject struct {
	owner   objectID
	verdict verdictOf
}

func readsCustom(k servedKind, opt Options) bool {
	name := k.name()
	if !k.list || !k.status || opt.Namespace != "" && !k.namespaced || k.Group == "" || scheme.Scheme.IsGroupRegistered(k.Group) {
		return false
	}
	return !(Conditions{Ignore: coveredKinds}).ignores(k.Resource, k.Group) && !(Conditions{Ignore: noisyKinds}).ignores(k.Resource, k.Group) && name != "" && !opt.Custom.ignores(k.Resource, k.Group)
}

// customResources reads the custom resources and keeps those that are not ready.
func customResources(ctx context.Context, dyn dynamic.Interface, kinds map[schema.GroupResource]servedKind, may rights, opt Options) (*customSet, map[objectID]customObject, error) {
	out := &customSet{}
	var ask []servedKind
	for _, k := range kinds {
		if !readsCustom(k, opt) {
			continue
		}
		if !may.mayList(k) {
			out.stats.NotAllowed = append(out.stats.NotAllowed, k.name())
			continue
		}
		ask = append(ask, k)
	}
	sort.Slice(ask, func(i, j int) bool { return ask[i].name() < ask[j].name() })

	all := map[objectID]customObject{}
	late, full := []string{}, false
	limited, cancel := context.WithTimeout(ctx, customBudget)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, customParallel)
	for _, k := range ask {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			seen := 0
			for next := ""; ; {
				mu.Lock()
				stop := out.stats.Objects >= maxCustom
				full = full || stop
				mu.Unlock()
				if stop {
					return
				}
				l, err := dyn.Resource(k.GroupVersionResource).Namespace(opt.Namespace).List(limited, metav1.ListOptions{Limit: pageSize, Continue: next})
				mu.Lock()
				switch {
				case err == nil:
				case apierrors.IsForbidden(err):
					out.stats.NotAllowed = append(out.stats.NotAllowed, k.name())
				case limited.Err() != nil:
					late = append(late, k.name())
				case !apierrors.IsNotFound(err) && !apierrors.IsMethodNotSupported(err):
					out.missed = append(out.missed, k.name())
				}
				if err != nil {
					mu.Unlock()
					return
				}
				if next == "" {
					out.stats.Kinds++
				}
				for i := range l.Items {
					out.look(&l.Items[i], k, opt, all)
				}
				seen += len(l.Items)
				next = l.GetContinue()
				if next != "" && seen >= maxPerKind {
					out.stats.Limits = append(out.stats.Limits, fmt.Sprintf("only the first %d of %s", seen, k.name()))
					next = ""
				}
				mu.Unlock()
				if next == "" {
					return
				}
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	slices.Sort(out.stats.Limits)
	if full {
		out.stats.Limits = append(out.stats.Limits, fmt.Sprintf("it stopped after %d objects", out.stats.Objects))
	}
	if len(late) > 0 {
		slices.Sort(late)
		out.stats.Limits = append(out.stats.Limits, fmt.Sprintf("%d kinds were not read within %s, such as %s", len(late), customBudget, some(late, 3)))
	}
	slices.Sort(out.stats.NotAllowed)
	slices.Sort(out.missed)
	return out, all, nil
}

func (s *customSet) look(u *unstructured.Unstructured, k servedKind, opt Options, all map[objectID]customObject) {
	s.stats.Objects++
	id := objectID{k.Group, u.GetKind(), u.GetNamespace(), u.GetName()}
	if id.kind == "" {
		id.kind = k.kind
	}
	verdict, f := opt.Custom.judge(u, opt.Now)
	o := customObject{verdict: verdict}
	if ref := metav1.GetControllerOf(u); ref != nil {
		gv, _ := schema.ParseGroupVersion(ref.APIVersion)
		o.owner = objectID{gv.Group, ref.Kind, u.GetNamespace(), ref.Name}
	}
	all[id] = o
	if verdict == bad || verdict == young {
		s.faults = append(s.faults, customFault{fault: f, id: id, kind: k.name(), born: u.GetCreationTimestamp().Time, young: verdict == young})
	}
}

// ownerOf finds the owner of an object. A cluster-wide object can own one in a
// namespace.
func ownerOf(id objectID, all map[objectID]customObject) (objectID, bool) {
	owner := all[id].owner
	if owner.name == "" {
		return owner, false
	}
	if _, ok := all[owner]; !ok {
		owner.namespace = ""
	}
	_, ok := all[owner]
	return owner, ok
}

// causes drops the objects that only repeat what another one says. Of a chain of
// owners the last one is the cause. A part of an object that is ready is old, such
// as a former revision.
func (s *customSet) causes(all map[objectID]customObject) {
	above := map[objectID]bool{}
	aboveYoung := map[objectID]bool{} // a part that may still pass does not explain an old fault
	for _, f := range s.faults {
		for id, hop := f.id, 0; hop < 5; hop++ {
			owner, ok := ownerOf(id, all)
			if !ok {
				break
			}
			if !f.young {
				above[owner] = true
			}
			aboveYoung[owner], id = true, owner
		}
	}
	s.faults = slices.DeleteFunc(s.faults, func(f customFault) bool {
		owner, ok := ownerOf(f.id, all)
		return above[f.id] || f.young && aboveYoung[f.id] || ok && all[owner].verdict == good
	})
}

// Objects are the custom resources behind one line.
type Objects struct {
	Kind      string `json:"kind"` // plural.group
	Condition string `json:"condition"`
	Reason    string `json:"reason,omitempty"`
	Count     int    `json:"count"`
	// Examples are the first ones that broke, as kind/namespace/name.
	Examples []string `json:"examples"`
}

// customItems puts objects of one kind with one reason in one line. A broken
// operator can make fifty of them unready at once.
func customItems(faults []customFault) []Item {
	type key struct{ kind, reason string }
	groups := map[key][]customFault{}
	for _, f := range faults {
		k := key{f.kind, f.reason}
		if k.reason == "" {
			k.reason = f.typ
		}
		groups[k] = append(groups[k], f)
	}
	var out []Item
	for k, list := range groups {
		start := func(f customFault) time.Time {
			if f.since.IsZero() {
				return f.born
			}
			return f.since
		}
		sort.Slice(list, func(i, j int) bool {
			if a, b := start(list[i]), start(list[j]); !a.Equal(b) {
				return a.Before(b)
			}
			return list[i].id.ref().String() < list[j].id.ref().String()
		})
		first := list[0]
		it := Item{Type: TypeCustom, Target: first.id.ref(), Symptom: first.typ + "=" + first.status, Status: "NOTREADY", Severity: model.SevWarning, Category: model.CatCustomResource,
			Objects: &Objects{Kind: k.kind, Condition: first.typ + "=" + first.status, Reason: first.reason, Count: len(list)}}
		for _, f := range list {
			if len(it.Objects.Examples) < maxExamples {
				it.Objects.Examples = append(it.Objects.Examples, f.id.ref().String())
			}
			it.stands = append(it.stands, f.id.ref().String())
			it.seen = append(append(it.seen, customKey(f)), f.alsoKeys...)
			it.AlsoFailing = append(it.AlsoFailing, f.also...)
			if !f.since.IsZero() && it.Since == nil {
				at := f.since.UTC()
				it.Since = &at
			}
		}
		it.Cause = fmt.Sprintf("%s is not ready", first.id.ref())
		if len(list) > 1 {
			it.Cause = fmt.Sprintf("%d %s are not ready", len(list), k.kind)
		}
		if first.reason != "" {
			it.Cause += " (" + first.reason + ")"
		}
		if m := analyze.CleanLine(strings.Join(strings.Fields(first.message), " ")); m != "" {
			it.Cause += ": " + m
		}
		it.Who, it.Next = whoFor(first, it.command())
		it.nextNoLog = it.Next
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i].Objects.Count, out[j].Objects.Count; a != b {
			return a > b
		}
		return out[i].Objects.Kind+out[i].Objects.Reason < out[j].Objects.Kind+out[j].Objects.Reason
	})
	return out
}

// stateKey is empty for one that nobody reported yet.
func (f customFault) stateKey() string {
	if f.young {
		return ""
	}
	return customKey(f)
}

func customKey(f customFault) string {
	return f.kind + "/" + f.id.namespace + "/" + f.id.name
}

func some(list []string, n int) string {
	if len(list) <= n {
		return strings.Join(list, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(list[:n], ", "), len(list)-n)
}

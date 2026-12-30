package gitops

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

const (
	sourceGroup = "source.toolkit.fluxcd.io"
	listPage    = 500
)

// updateResources are the kinds behind Update, by the name a target has.
var updateResources = map[string]schema.GroupResource{
	"kustomization":  fluxKustomizationGVR.GroupResource(),
	"helmrelease":    fluxHelmReleaseGVR.GroupResource(),
	"application":    argocdAppGVR.GroupResource(),
	"gitrepository":  {Group: sourceGroup, Resource: "gitrepositories"},
	"ocirepository":  {Group: sourceGroup, Resource: "ocirepositories"},
	"helmrepository": {Group: sourceGroup, Resource: "helmrepositories"},
	"helmchart":      {Group: sourceGroup, Resource: "helmcharts"},
	"bucket":         {Group: sourceGroup, Resource: "buckets"},
}

// updateOrder is the order in which a scan lists them.
var updateOrder = []string{"kustomization", "helmrelease", "gitrepository", "ocirepository", "helmrepository", "helmchart", "bucket", "application"}

// Serves returns the version in which the cluster serves a kind.
type Serves func(schema.GroupResource) (schema.GroupVersionResource, bool)

// Failing is an update to report, and what it holds back.
type Failing struct {
	Update
	// Affects are the updates that take their manifests from this source.
	Affects []model.ResourceRef
}

// Updates is what a scan learns from Flux and Argo CD.
type Updates struct {
	Failing []Failing
	// Early began to fail a moment ago, and can pass. Or it goes in right now.
	Early []Failing
	// Degraded apps are synced. They are for whoever finds the broken workload.
	Degraded []Update
	// Suspended, Drifted, Held and Unused are no faults, only worth knowing. Held
	// apps have automated sync, and it does not start.
	Suspended, Drifted, Unused []model.ResourceRef
	// Unsure are broken sources whose users could not all be read.
	Unsure []model.ResourceRef
	Held   []Update
	// Missed are the kinds that could not be read.
	Missed []string

	apps  []unstructured.Unstructured
	flux  []*unstructured.Unstructured
	index *managers // made when somebody asks
}

// List reads all updates, or those that touch one namespace. A kind that the
// cluster does not have is left out.
func List(ctx context.Context, dyn dynamic.Interface, serves Serves, ns string, now time.Time) (*Updates, error) {
	out := &Updates{}
	found := map[model.ResourceRef]*Update{}
	var order []model.ResourceRef
	for _, kind := range updateOrder {
		gvr, ok := serves(updateResources[kind])
		if !ok {
			continue
		}
		list, err := listIn(ctx, dyn, gvr, ns)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			out.Missed = append(out.Missed, gvr.Resource+"."+gvr.Group)
		}
		if kind == "application" {
			out.apps = list
		}
		for i := range list {
			if !touches(&list[i], ns) {
				continue
			}
			u := inspect(&list[i], now)
			if found[u.Ref] == nil {
				order = append(order, u.Ref)
				if kind == "kustomization" || kind == "helmrelease" {
					out.flux = append(out.flux, &list[i])
				}
			}
			found[u.Ref] = &u
		}
	}
	out.sort(order, found, ns, now)
	return out, nil
}

// listIn reads the namespace of the scan, and the one where Flux keeps the
// objects of the whole cluster. An Application can be anywhere.
func listIn(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, ns string) ([]unstructured.Unstructured, error) {
	places := []string{ns}
	if ns != "" && gvr.Group == argocdAppGVR.Group {
		places = []string{""}
	} else if ns != "" && ns != fluxNamespace {
		places = []string{ns, fluxNamespace}
	}
	out, err := listPages(ctx, dyn, gvr, places[0])
	if apierrors.IsForbidden(err) && places[0] != ns {
		out, _ = listPages(ctx, dyn, gvr, ns) // less is still something, and err says so
	}
	for _, p := range places[1:] {
		more, moreErr := listPages(ctx, dyn, gvr, p)
		out, err = append(out, more...), errors.Join(err, moreErr)
	}
	return out, err
}

// listPages is shared by all investigations of a scan, see collect.ShareLists.
func listPages(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, ns string) ([]unstructured.Unstructured, error) {
	return collect.List(ctx, gvr.String()+"/"+ns, func() ([]unstructured.Unstructured, error) { return readPages(ctx, dyn, gvr, ns) })
}

func readPages(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, ns string) ([]unstructured.Unstructured, error) {
	var out []unstructured.Unstructured
	for next := ""; ; {
		l, err := dyn.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{Limit: listPage, Continue: next})
		if err != nil {
			return out, err
		}
		out = append(out, l.Items...)
		if next = l.GetContinue(); next == "" {
			return out, nil
		}
	}
}

// touches reports whether an object belongs to a scan of one namespace: it is
// there, or it puts something there. A source counts through what uses it.
func touches(u *unstructured.Unstructured, ns string) bool {
	if ns == "" || u.GetNamespace() == ns {
		return true
	}
	switch strings.ToLower(u.GetKind()) {
	case "application":
		return deploysHere(u) && nestedString(u, "spec", "destination", "namespace") == ns
	case "kustomization":
		if otherCluster(u) {
			return false
		}
		if nestedString(u, "spec", "targetNamespace") == ns {
			return true
		}
		entries, _, _ := unstructured.NestedSlice(u.Object, "status", "inventory", "entries")
		return slices.ContainsFunc(entries, func(x any) bool {
			e, _ := x.(map[string]any)
			return strings.HasPrefix(str(e, "id"), ns+"_")
		})
	case "helmrelease":
		in, _ := release(u)
		return in == ns && !otherCluster(u)
	}
	return true
}

// sort decides what each object that is not fine means for the others.
func (us *Updates) sort(order []model.ResourceRef, found map[model.ResourceRef]*Update, ns string, now time.Time) {
	users := map[model.ResourceRef][]*Update{} // source to what takes from it
	use := func(source model.ResourceRef, u *Update) {
		if source.Name != "" && !slices.Contains(users[source], u) {
			users[source] = append(users[source], u)
		}
	}
	for _, ref := range order {
		u := found[ref]
		if u.State == StateSuspended || ref.Kind != "kustomization" && ref.Kind != "helmrelease" {
			continue
		}
		use(u.Source, u)
		chart := found[chartOf(u.obj)]
		if chart == nil && u.Source.Kind == "helmchart" {
			chart = found[u.Source]
		}
		if chart != nil {
			use(chart.Source, u)
			u.ofChart(chart)
		}
		u.attempted(found[u.Source])
	}
	covered := map[model.ResourceRef]bool{}
	for _, ref := range order {
		s := found[ref]
		if !isSource(ref.Kind) || ref.Kind == "helmchart" || !s.Broken() {
			continue
		}
		if len(users[ref]) == 0 {
			// In a scan of one namespace the users can be in another one.
			switch {
			case ns == "" && !slices.ContainsFunc(us.Missed, readsSource):
				us.Unused = append(us.Unused, ref)
			case ns == "" || ref.Namespace == ns:
				us.Unsure = append(us.Unsure, ref)
			}
			continue
		}
		f, overdue := Failing{Update: *s}, s.Overdue(now)
		for _, u := range users[ref] {
			f.Affects = append(f.Affects, u.Ref)
			if u.State == StateFailed && ofSource(u.Reason) && (overdue || !u.Overdue(now)) {
				covered[u.Ref] = true
			}
		}
		if overdue {
			us.Failing = append(us.Failing, f)
		} else {
			us.Early = append(us.Early, f)
		}
	}
	for _, ref := range order {
		u := found[ref]
		switch {
		case isSource(ref.Kind) || covered[ref]:
		case u.State == StateSuspended:
			us.Suspended = append(us.Suspended, ref)
		case u.State == StateDrifted:
			us.Drifted = append(us.Drifted, ref)
		case u.State == StateOutOfSync:
			us.Held = append(us.Held, *u)
		case u.State == StateDegraded:
			us.Degraded = append(us.Degraded, *u)
		case u.Overdue(now):
			us.Failing = append(us.Failing, Failing{Update: *u})
		case u.Broken() || u.State == StateProgressing:
			us.Early = append(us.Early, Failing{Update: *u})
		}
	}
	sort.SliceStable(us.Failing, func(i, j int) bool {
		a, b := us.Failing[i], us.Failing[j]
		if x, y := a.State == StateWaiting, b.State == StateWaiting; x != y {
			return y
		}
		return len(a.Affects) > len(b.Affects)
	})
}

// readsSource reports a kind, as in Missed, whose objects take from a source.
func readsSource(missed string) bool {
	kind, _, _ := strings.Cut(missed, ".")
	return kind == fluxKustomizationGVR.Resource || kind == fluxHelmReleaseGVR.Resource
}

func isSource(kind string) bool { return updateResources[kind].Group == sourceGroup }

// ofSource reports a reason that points at the source and not at the object.
func ofSource(reason string) bool {
	return reason == "ArtifactFailed" || reason == "SourceNotReady" || reason == fromChart
}

// fromChart is the reason of a release whose chart cannot be fetched.
const fromChart = "ChartFailed"

// ofChart gives a HelmRelease the failure of its HelmChart. Flux names that
// object itself, so nobody would look for it. With an old chart in store the
// release stays ready, and its message says nothing about the new version.
func (u *Update) ofChart(chart *Update) {
	if chart.State != StateFailed || u.State != StateOK && !ofSource(u.Reason) {
		return
	}
	since := chart.Since
	if u.State == StateFailed {
		since = earliest(since, u.Since)
	}
	u.State, u.Reason, u.Message, u.Since = StateFailed, fromChart, chart.Message, since
	if want := nestedString(u.obj, "spec", "chart", "spec", "version"); want != "" {
		u.Revision = want
	}
}

// attempted improves the start of a failure: the revision that fails cannot be
// older than the artifact, and it was tried when the artifact was new.
func (u *Update) attempted(source *Update) {
	if source == nil || u.State != StateFailed || u.Revision == "" || u.Revision == u.Applied || source.Applied != u.Revision {
		return
	}
	if t := artifactTime(source.obj); !t.IsZero() {
		u.Since = earliest(u.Since, t.Time)
	}
}

// serves returns which version of a kind the cluster serves. The kinds of Flux
// moved to v1 one after the other.
func (c *Collector) serves(gr schema.GroupResource) (schema.GroupVersionResource, bool) {
	versions := []string{"v1", "v1beta2"}
	switch gr.Group {
	case argocdAppGVR.Group:
		versions = []string{"v1alpha1"}
	case fluxHelmReleaseGVR.Group:
		versions = []string{"v2"}
	case fluxKustomizationGVR.Group:
		versions = []string{"v1"}
	}
	for _, v := range versions {
		gvr := gr.WithVersion(v)
		if (&run{Collector: c}).served(gvr) {
			return gvr, true
		}
	}
	return schema.GroupVersionResource{}, false
}

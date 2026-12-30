package gitops

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/GlediLami/kubetective/internal/model"
)

// Deploy is one change that Flux or Argo CD made.
type Deploy struct {
	Ref model.ResourceRef
	// Revision is empty when the tool does not say for certain which one it was.
	Revision          string
	Started, Finished time.Time
	// Status is what Helm says about the release, such as "failed".
	Status string
	// ByHand is set when somebody started the sync in Argo CD.
	ByHand bool

	obj  *unstructured.Unstructured
	apps *appIndex
}

// Manages reports whether the update of this deploy put the workload there.
func (d Deploy) Manages(w Workload) bool {
	if d.obj == nil {
		return false
	}
	set := &objectSet{byKey: map[string]*object{}}
	o := set.add(w.Kind, w.Namespace, w.Name, false)
	o.labels, o.annotations = w.Labels, w.Annotations
	if d.Ref.Kind == "application" {
		o.app = d.apps.tracking(o)
		return len(argocdMatch(d.obj, set.list).objects) > 0
	}
	return !otherCluster(d.obj) && len(fluxMatch(d.obj, set.list).objects) > 0
}

// Deploys returns the deploys that ended in a window, in no order. A tool keeps
// only the last ones of each object: ten in Argo CD, five in Flux.
func Deploys(ctx context.Context, dyn dynamic.Interface, serves Serves, ns string, from, to time.Time) (out []Deploy, missed []string, err error) {
	for _, kind := range []string{"kustomization", "helmrelease", "application"} {
		gvr, ok := serves(updateResources[kind])
		if !ok {
			continue
		}
		list, err := listIn(ctx, dyn, gvr, ns)
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if err != nil {
			missed = append(missed, gvr.Resource+"."+gvr.Group)
		}
		var index *appIndex
		if kind == "application" {
			index = indexApps(list)
		}
		for i := range list {
			if !touches(&list[i], ns) || otherCluster(&list[i]) || kind == "application" && !deploysHere(&list[i]) {
				continue
			}
			for _, d := range deploysOf(&list[i]) {
				if d.Finished.Before(from) || d.Finished.After(to) {
					continue
				}
				d.Ref, d.obj = refOf(&list[i]), &list[i]
				d.apps = index
				out = append(out, d)
			}
		}
	}
	return out, missed, nil
}

func deploysOf(u *unstructured.Unstructured) []Deploy {
	var out []Deploy
	history, _, _ := unstructured.NestedSlice(u.Object, "status", "history")
	switch u.GetKind() {
	case "HelmRelease":
		for _, x := range history {
			h, _ := x.(map[string]any)
			t := at(str(h, "lastDeployed"))
			out = append(out, Deploy{Started: t, Finished: t, Revision: str(h, "chartVersion"), Status: str(h, "status")})
		}
	case "Application":
		for _, x := range history {
			h, _ := x.(map[string]any)
			d := Deploy{Started: at(str(h, "deployStartedAt")), Finished: at(str(h, "deployedAt")), Revision: str(h, "revision")}
			if d.Started.IsZero() {
				d.Started = d.Finished
			}
			by, _ := h["initiatedBy"].(map[string]any)
			d.ByHand = by["automated"] != true && str(by, "username") != ""
			out = append(out, d)
		}
	default:
		p := map[string]any{}
		fluxState(u, nil, p)
		list, _ := p["deploys"].([]any)
		for _, x := range list {
			h, _ := x.(map[string]any)
			d := Deploy{Started: at(str(h, "started")), Finished: at(str(h, "finished")), Revision: str(h, "revision")}
			out = append(out, d)
		}
	}
	return out
}

// Package gitops implements the GitOps collector: it reads Flux
// Kustomization/HelmRelease and ArgoCD Application custom resources via the
// dynamic client and normalizes their sync/reconcile state into gitops.state
// observations - "what the GitOps controller thinks of the workload".
//
// Only objects that manage the target are collected (see match.go). A cluster
// runs the apps of many teams, and a broken one next door explains nothing.
//
// The collector is failure-tolerant: missing CRDs are silent, and a refused read
// becomes a read.failed observation, which the engine reports as a gap.
package gitops

import (
	"context"
	"fmt"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
)

var (
	fluxKustomizationGVR = schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}
	fluxHelmReleaseGVR   = schema.GroupVersionResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}
	argocdAppGVR         = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
)

// fluxNamespace is where central Flux setups keep everything.
const fluxNamespace = "flux-system"

// Discovery says which APIs the cluster serves. Every authenticated user may ask.
type Discovery interface {
	ServerResourcesForGroupVersion(groupVersion string) (*metav1.APIResourceList, error)
}

// Collector reads GitOps custom resources from the cluster.
type Collector struct {
	dyn  dynamic.Interface
	disc Discovery // optional
}

var _ collect.Collector = (*Collector)(nil)

func New(dyn dynamic.Interface) *Collector { return &Collector{dyn: dyn} }

// WithDiscovery lets the collector tell "may not read Argo CD" from "there is no
// Argo CD". The API server refuses both in the same way.
func (c *Collector) WithDiscovery(d Discovery) *Collector {
	c.disc = d
	return c
}

func (c *Collector) ID() string { return "gitops" }

// run is the state of one Collect call.
type run struct {
	*Collector
	objects   []*object
	installed bool // some GitOps API answered or exists
	unread    k8scollect.Unread
	obs       []model.Observation
	refs      []model.SourceRef
}

func (c *Collector) Collect(ctx context.Context, scope *collect.ScopePlan) ([]model.Observation, []model.SourceRef, error) {
	if c.dyn == nil || len(scope.Targets) == 0 {
		return nil, nil, nil
	}
	r := &run{Collector: c}
	if t := scope.Targets[0]; model.IsUpdateKind(t.Kind) {
		if len(scope.EvidenceRequests) > 0 {
			return nil, nil, nil // one read says everything
		}
		t.Kind = model.CanonicalKind(t.Kind)
		r.target(ctx, t, scope.Now)
		return append(r.obs, r.unread.Observations("gitops", t)...), r.refs, nil
	}
	r.objects = r.objectsOf(ctx, scope)
	if len(r.objects) == 0 {
		return nil, nil, nil
	}
	r.flux(ctx, fluxKustomizationGVR)
	r.flux(ctx, fluxHelmReleaseGVR)
	r.argocd(ctx)
	if !r.installed {
		return nil, nil, nil // without GitOps, nothing is missing
	}
	return append(r.obs, r.unread.Observations("gitops", scope.Targets[0])...), r.refs, nil
}

// flux follows the labels that Flux puts on what it applies. They name one
// object, in any namespace. Only without them are the usual namespaces listed.
func (r *run) flux(ctx context.Context, gvr schema.GroupVersionResource) {
	seen := map[string]bool{}
	for _, o := range r.objects {
		ns, name := o.labels[gvr.Group+"/namespace"], o.labels[gvr.Group+"/name"]
		if ns == "" || name == "" || seen[ns+"/"+name] {
			continue
		}
		seen[ns+"/"+name] = true
		u, err := r.dyn.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if r.failed(gvr, ns, err) || otherCluster(u) {
			continue
		}
		r.addFlux(u, match{by: "labels", objects: []*object{o}})
	}
	if len(seen) > 0 {
		return
	}
	for _, ns := range r.fluxNamespaces() {
		list, err := listPages(ctx, r.dyn, gvr, ns)
		if r.failed(gvr, ns, err) {
			continue
		}
		for i := range list {
			u := &list[i]
			if m := fluxMatch(u, r.objects); len(m.objects) > 0 && !otherCluster(u) {
				r.addFlux(u, m)
			}
		}
	}
}

func (r *run) fluxNamespaces() []string {
	set := map[string]string{fluxNamespace: ""}
	for _, o := range r.objects {
		if o.namespace != "" {
			set[o.namespace] = ""
		}
	}
	return sortedKeys(set)
}

// argocd lists all Applications: they live in any namespace, and nothing on the
// workload says in which one.
func (r *run) argocd(ctx context.Context) {
	list, err := listPages(ctx, r.dyn, argocdAppGVR, "")
	if r.failed(argocdAppGVR, "", err) {
		return
	}
	index := indexApps(list)
	for _, o := range r.objects {
		o.app = index.tracking(o)
	}
	for i := range list {
		if m := argocdMatch(&list[i], r.objects); len(m.objects) > 0 {
			r.add(argocdObservation(&list[i], m))
		}
	}
}

// failed notes why a read brought nothing. A missing CRD is a normal, silent
// condition for clusters without Flux or Argo CD.
func (r *run) failed(gvr schema.GroupVersionResource, ns string, err error) bool {
	switch {
	case err == nil:
		r.installed = true
		return false
	case apierrors.IsNotFound(err) || meta.IsNoMatchError(err):
	case !r.served(gvr):
	default:
		r.installed = true
		r.unread.Note(err, gvr, ns)
	}
	return true
}

// served is true when in doubt, so that a gap is shown rather than hidden.
func (r *run) served(gvr schema.GroupVersionResource) bool {
	if r.disc == nil {
		return true
	}
	list, err := r.disc.ServerResourcesForGroupVersion(gvr.GroupVersion().String())
	if err != nil {
		return !apierrors.IsNotFound(err)
	}
	for _, res := range list.APIResources {
		if res.Name == gvr.Resource {
			return true
		}
	}
	return false
}

func (r *run) add(o model.Observation) {
	r.obs = append(r.obs, o)
	r.refs = append(r.refs, o.Source)
}

func (r *run) addFlux(u *unstructured.Unstructured, m match) {
	lower := "kustomization"
	if u.GetKind() == "HelmRelease" {
		lower = "helmrelease"
	}
	payload := m.payload(map[string]any{
		"controller": "flux",
		"kind":       u.GetKind(),
		"revision":   nestedString(u, "status", "lastAppliedRevision"),
		"condition":  conditionSummary(u),
	})
	fluxState(u, m.objects, payload)
	if up := inspect(u, time.Now()); up.Broken() {
		payload["update"] = updatePayload(up)
	}
	if lower == "kustomization" {
		payload["source_ref"] = nestedString(u, "spec", "sourceRef", "name")
	}
	r.add(collect.NewObservation(
		"gitops.state",
		model.SourceRef{System: "gitops", Query: "flux " + lower + " status"},
		u.GetCreationTimestamp().Time,
		model.ResourceRef{Kind: lower, Namespace: u.GetNamespace(), Name: u.GetName()},
		payload,
		1.0,
	))
}

func argocdObservation(u *unstructured.Unstructured, m match) model.Observation {
	payload := m.payload(map[string]any{
		"controller": "argocd",
		"kind":       "Application",
		"health":     nestedString(u, "status", "health", "status"),
		"sync":       nestedString(u, "status", "sync", "status"),
		"revision":   nestedString(u, "status", "sync", "revision"),
	})
	payload["app_namespace"] = u.GetNamespace()
	argocdState(u, m.objects, payload)
	return collect.NewObservation(
		"gitops.state",
		model.SourceRef{System: "gitops", Query: "argocd application status"},
		u.GetCreationTimestamp().Time,
		model.ResourceRef{Kind: "application", Namespace: nestedString(u, "spec", "destination", "namespace"), Name: u.GetName()},
		payload,
		1.0,
	)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// conditionSummary condenses the Ready/Reconciling condition into one string.
func conditionSummary(u *unstructured.Unstructured) string {
	// An object that no controller looked at yet has no status.
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if m["type"] != "Ready" {
			continue
		}
		text := str(m, "reason")
		if msg := str(m, "message"); msg != "" {
			text = truncate(msg, 240)
		}
		return fmt.Sprintf("Ready:%s (%s)", str(m, "status"), text)
	}
	return ""
}

func nestedString(u *unstructured.Unstructured, fields ...string) string {
	v, found, err := unstructured.NestedString(u.Object, fields...)
	if err != nil || !found {
		return ""
	}
	return v
}

func truncate(s string, n int) string {
	s = redact.Credentials(s) // before the cut, which can hide what a password looks like
	return analyze.ShortMessage(s, n)
}

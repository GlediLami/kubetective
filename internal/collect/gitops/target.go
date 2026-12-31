package gitops

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

const maxSimilar = 3

// target reads one GitOps object, what it takes its manifests from, and what it
// waits for.
func (r *run) target(ctx context.Context, t model.ResourceRef, now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	gvr, ok := r.serves(updateResources[t.Kind])
	if !ok {
		r.add(collect.NewObservation("target.missing", source("read the target"), time.Time{}, t, map[string]any{}, 1.0))
		return
	}
	obj, err := r.dyn.Resource(gvr).Namespace(t.Namespace).Get(ctx, t.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		p := map[string]any{}
		if s := r.similar(ctx, gvr, t); len(s) > 0 {
			p["similar"] = s
		}
		r.add(collect.NewObservation("target.missing", source("read the target"), time.Time{}, t, p, 1.0))
		return
	case err != nil:
		r.unread.Note(err, gvr, t.Namespace)
		r.add(collect.NewObservation("target.unread", source("read the target"), time.Time{}, t, map[string]any{}, 1.0))
		return
	}
	u := inspect(obj, now)
	var around []Update
	if u.State != StateSuspended {
		around = r.follow(ctx, &u, now)
	}
	r.add(updateObservation(u, now))
	for _, a := range around {
		o := updateObservation(a, now)
		o.Payload["context"] = true // the target comes first, and is the only one without
		r.add(o)
	}
}

// follow reads the objects around an update that can explain it.
func (r *run) follow(ctx context.Context, u *Update, now time.Time) (around []Update) {
	if chart := r.update(ctx, chartOf(u.obj), now); chart != nil {
		u.ofChart(chart)
	}
	if src := r.update(ctx, u.Source, now); src != nil {
		u.attempted(src)
		if src.Ref.Kind == "helmchart" {
			u.ofChart(src)
		} else if src.Broken() || src.State == StateSuspended {
			around = append(around, *src)
		}
	}
	if dep := r.update(ctx, u.WaitsFor, now); dep != nil {
		around = append(around, *dep)
	}
	if u.State == StateFailed && u.Message == "" && u.Reason != "NotSeen" {
		u.Message = r.lastWarning(ctx, u.Ref)
	}
	return around
}

// update reads another object. One that is not there is an answer, and the
// message of the controller already says so.
func (r *run) update(ctx context.Context, ref model.ResourceRef, now time.Time) *Update {
	if ref.Name == "" {
		return nil
	}
	gvr, ok := r.serves(updateResources[ref.Kind])
	if !ok {
		return nil
	}
	obj, err := r.dyn.Resource(gvr).Namespace(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
	if err != nil {
		r.unread.Note(err, gvr, ref.Namespace)
		return nil
	}
	u := inspect(obj, now)
	return &u
}

// lastWarning is the message of the last failed try. While Flux tries again, the
// status does not have it.
func (r *run) lastWarning(ctx context.Context, ref model.ResourceRef) string {
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "events"}
	list, err := r.dyn.Resource(gvr).Namespace(ref.Namespace).List(ctx, metav1.ListOptions{FieldSelector: "type=Warning,involvedObject.name=" + ref.Name})
	if err != nil {
		r.unread.Note(err, gvr, ref.Namespace)
		return ""
	}
	var message, newest string
	for i := range list.Items {
		e := &list.Items[i]
		if nestedString(e, "type") != "Warning" || nestedString(e, "involvedObject", "name") != ref.Name || !strings.EqualFold(nestedString(e, "involvedObject", "kind"), ref.Kind) {
			continue
		}
		if t := nestedString(e, "lastTimestamp"); message == "" || before(newest, t) {
			newest, message = t, nestedString(e, "message")
		}
	}
	message, _ = collect.EventMessage(message)
	return message
}

// similar offers objects of the same name in other namespaces first. Nobody
// remembers whether an Application is in argocd or in the namespace it fills.
func (r *run) similar(ctx context.Context, gvr schema.GroupVersionResource, t model.ResourceRef) []string {
	list, err := listPages(ctx, r.dyn, gvr, "")
	if err != nil {
		list, _ = listPages(ctx, r.dyn, gvr, t.Namespace)
	}
	var same, close []string
	for i := range list {
		ns, name := list[i].GetNamespace(), list[i].GetName()
		switch {
		case name == t.Name:
			same = append(same, t.Kind+"/"+ns+"/"+name)
		case strings.Contains(name, t.Name) || strings.Contains(t.Name, name):
			close = append(close, t.Kind+"/"+ns+"/"+name)
		}
	}
	sort.Strings(same)
	sort.Strings(close)
	all := append(same, close...)
	return all[:min(len(all), maxSimilar)]
}

func source(query string) model.SourceRef { return model.SourceRef{System: "gitops", Query: query} }

// updatePayload is what the controller says about an update. The state of a managed
// workload carries it too, so that both name the same cause.
func updatePayload(u Update) map[string]any {
	p := map[string]any{"state": u.State}
	put := func(k, v string) {
		if v != "" {
			p[k] = v
		}
	}
	put("reason", u.Reason)
	put("message", truncate(u.Message, 1500))
	put("revision", u.Revision)
	put("applied_revision", u.Applied)
	if !u.LastSync.IsZero() {
		p["last_sync"] = u.LastSync.UTC().Format(time.RFC3339)
	}
	if u.Source.Name != "" {
		p["source_object"] = u.Source.String()
	}
	if u.WaitsFor.Name != "" {
		p["waits_for"] = u.WaitsFor.String()
	}
	return p
}

func updateObservation(u Update, now time.Time) model.Observation {
	p := updatePayload(u)
	if ns := destination(u.obj); ns != "" {
		p["app_namespace"] = ns
	}
	if conds := condsOf(u.obj); conds["Remediated"].status == "True" {
		p["rolled_back"] = true
		for prefix, what := range map[string]string{"Rollback": "rollback", "Uninstall": "uninstall"} {
			if strings.HasPrefix(conds["Remediated"].reason, prefix) {
				p["remediation"] = what
			}
		}
		if s := releaseChange(u.obj); s != "" {
			p["release_change"] = s
		}
	}
	if !u.Since.IsZero() && u.Broken() {
		p["failing_seconds"] = int64(now.Sub(u.Since).Seconds())
	}
	if g := objectGroup(u); g != "" {
		p["object_group"] = g
	}
	return collect.NewObservation("gitops.update", source("GET "+u.Ref.String()), u.Since, u.Ref, p, 1.0)
}

// releaseChange says what differs between the release that failed and the one that
// runs. The history of a HelmRelease has digests of the values, not the values.
func releaseChange(u *unstructured.Unstructured) string {
	list, _, _ := unstructured.NestedSlice(u.Object, "status", "history")
	var failed, good map[string]any
	for _, x := range list { // the newest comes first
		h, _ := x.(map[string]any)
		switch status := str(h, "status"); {
		case status == "failed" && failed == nil:
			failed = h
		case (status == "deployed" || status == "superseded") && good == nil:
			good = h
		}
	}
	if failed == nil || good == nil {
		return ""
	}
	from, to := str(good, "chartVersion"), str(failed, "chartVersion")
	a, b := str(good, "configDigest"), str(failed, "configDigest")
	switch {
	case from == "" || to == "" || a == "" || b == "":
		return ""
	case from != to && a != b:
		return fmt.Sprintf("the chart (from %s to %s) and the values", from, to)
	case from != to:
		return fmt.Sprintf("the chart (from %s to %s, with the same values)", from, to)
	case a != b:
		return fmt.Sprintf("the values (the chart is %s as before)", to)
	}
	return ""
}

var (
	argoObjectRE = regexp.MustCompile(`^waiting for [a-z ]+ of ([a-z0-9.-]+)/[A-Z][A-Za-z]+/`)
	fluxObjectRE = regexp.MustCompile(`\b([A-Z][A-Za-z]+)/([a-z0-9-]+)/([a-z0-9](?:[a-z0-9.-]*[a-z0-9])?)`)
)

// objectGroup is the API group of the object that the message names first. Argo CD
// writes it there. Flux does not, but it keeps a list of what it applied.
func objectGroup(u Update) string {
	if m := argoObjectRE.FindStringSubmatch(u.Message); m != nil {
		return m[1]
	}
	m := fluxObjectRE.FindStringSubmatch(u.Message)
	if m == nil {
		return ""
	}
	entries, _, _ := unstructured.NestedSlice(u.obj.Object, "status", "inventory", "entries")
	for _, x := range entries {
		e, _ := x.(map[string]any)
		// <namespace>_<name>_<group>_<kind>
		if id := strings.Split(str(e, "id"), "_"); len(id) == 4 && id[0] == m[2] && id[1] == m[3] && id[3] == m[1] {
			return id[2]
		}
	}
	return ""
}

// destination is the namespace that an Application fills. Argo CD leaves it out
// of its messages.
func destination(u *unstructured.Unstructured) string {
	return nestedString(u, "spec", "destination", "namespace")
}

// Fact is the observation that an investigation of the update starts from.
func (u Update) Fact(now time.Time) model.Observation { return updateObservation(u, now) }

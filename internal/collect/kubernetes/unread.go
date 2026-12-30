package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// A read that fails must be visible, or the report reads as if there was nothing
// to find. Each one becomes a read.failed fact, and the engine turns those into
// evidence gaps. They are facts and not errors, so a replay shows them too.
//
// Some reads can only explain a failure that something else already shows. The
// engine leaves them out when nothing is broken.
const (
	needTrouble = "trouble" // only matters when something is broken
	needDNS     = "dns"     // only matters when name resolution fails
)

type blindSpot struct{ resource, namespace, lost, need, reason string }

// Unread are the reads that failed. The collector for Flux and Argo CD uses it
// too, so that a report has one way to say this.
type Unread []blindSpot

func refused(err error) bool { return apierrors.IsForbidden(err) }

// unread notes a read that failed. Something that does not exist is an answer.
func (c *run) unread(err error, resource, ns string) {
	c.unreadFor(err, resource, ns, lost(resource), "")
}

func (c *run) unreadFor(err error, resource, ns, lost, need string) {
	c.blind.note(err, resource, ns, lost, need)
}

// capped notes what was left out, because a node can have pods of many namespaces.
func (c *run) capped(resource, lost string) {
	c.blind = append(c.blind, blindSpot{resource: resource, lost: lost, reason: fmt.Sprintf("only %d namespaces of a node are read", maxNamespaces)})
}

// Note adds a read that failed, with what the Reads list says about its kind.
func (u *Unread) Note(err error, gvr schema.GroupVersionResource, ns string) {
	u.NoteFor(err, gvr, ns, lost(nameOf(gvr)))
}

// NoteFor is Note with its own text for what the failure hides.
func (u *Unread) NoteFor(err error, gvr schema.GroupVersionResource, ns, lost string) {
	u.note(err, nameOf(gvr), ns, lost, "")
}

func (u *Unread) note(err error, resource, ns, lost, need string) {
	if err == nil || apierrors.IsNotFound(err) || errors.Is(err, context.Canceled) {
		return
	}
	b := blindSpot{resource: resource, namespace: ns, lost: lost, need: need}
	if !refused(err) {
		// The text of an error can hold addresses, so only its kind is kept.
		if b.reason = string(apierrors.ReasonForError(err)); b.reason == "" {
			b.reason = "no answer"
		}
	}
	for i, have := range *u {
		if have.resource == resource && have.namespace == ns && have.lost == lost {
			if need == "" {
				(*u)[i].need = ""
			}
			return
		}
	}
	*u = append(*u, b)
}

// Observations carry no time, so they stay out of the timeline.
func (u Unread) Observations(system string, target model.ResourceRef) []model.Observation {
	sort.Slice(u, func(i, j int) bool {
		a, b := u[i], u[j]
		return a.resource+"/"+a.namespace+"/"+a.lost < b.resource+"/"+b.namespace+"/"+b.lost
	})
	var out []model.Observation
	for _, b := range u {
		p := map[string]any{"resource": b.resource, "in_namespace": b.namespace, "lost": b.lost, "refused": b.reason == ""}
		if b.reason != "" {
			p["reason"] = b.reason
		}
		if b.need != "" {
			p["need"] = b.need
		}
		out = append(out, collect.NewObservation("read.failed", model.SourceRef{System: system, Query: "read " + b.resource}, time.Time{}, target, p, 1.0))
	}
	return out
}

// served reports whether the cluster has an extension API. An account without
// rights gets the same refusal for a kind that is there and for one that is not.
func (c *run) served(gvr schema.GroupVersionResource) bool {
	_, err := c.client.Discovery().ServerResourcesForGroupVersion(gvr.GroupVersion().String())
	return !apierrors.IsNotFound(err)
}

func splitSubresource(resource string) (string, string) {
	name, sub, _ := strings.Cut(resource, "/")
	return name, sub
}

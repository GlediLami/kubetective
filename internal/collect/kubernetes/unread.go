package kubernetes

import (
	"context"
	"errors"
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

func refused(err error) bool { return apierrors.IsForbidden(err) }

// unread notes a read that failed. Something that does not exist is an answer.
func (c *run) unread(err error, resource, ns string) {
	c.unreadFor(err, resource, ns, lost(resource), "")
}

func (c *run) unreadFor(err error, resource, ns, lost, need string) {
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
	for i, have := range c.blind {
		if have.resource == resource && have.namespace == ns && have.lost == lost {
			if need == "" {
				c.blind[i].need = ""
			}
			return
		}
	}
	c.blind = append(c.blind, b)
}

// blindObservations carry no time, so they stay out of the timeline.
func (c *run) blindObservations(target model.ResourceRef) []model.Observation {
	sort.Slice(c.blind, func(i, j int) bool {
		a, b := c.blind[i], c.blind[j]
		return a.resource+"/"+a.namespace+"/"+a.lost < b.resource+"/"+b.namespace+"/"+b.lost
	})
	var out []model.Observation
	for _, b := range c.blind {
		p := map[string]any{"resource": b.resource, "in_namespace": b.namespace, "lost": b.lost, "refused": b.reason == ""}
		if b.reason != "" {
			p["reason"] = b.reason
		}
		if b.need != "" {
			p["need"] = b.need
		}
		out = append(out, collect.NewObservation("read.failed", model.SourceRef{System: "k8s", Query: "read " + b.resource}, time.Time{}, target, p, 1.0))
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

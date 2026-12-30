package analyze

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/GlediLami/kubetective/internal/model"
)

// Injection is a setting of a pod that its workload does not have. A LimitRange, a
// VerticalPodAutoscaler or a webhook put it in when the pod was made.
type Injection struct {
	Container, Field string // Field is "container" when all of it was added
	By, Name         string // empty when nothing says who did it
	Changed          bool   // the workload sets another value
}

// Injected returns the first of these fields that was injected into a container, or
// into any container when no name is given. A container that was added as a whole
// always counts.
func Injected(obs []model.Observation, pod model.ResourceRef, container string, fields ...string) (Injection, bool) {
	for _, o := range obs {
		name := str(o.Payload, "container")
		if o.Kind != "container.spec" || o.Resource != pod || container != "" && name != container {
			continue
		}
		for _, m := range PayloadMaps(o.Payload, "injected") {
			field := str(m, "field")
			if field == "container" && container != "" || slices.Contains(fields, field) {
				return Injection{Container: name, Field: field, By: str(m, "by_kind"), Name: str(m, "by_name"), Changed: m["changed"] == true}, true
			}
		}
	}
	return Injection{}, false
}

// Source names who set it, or is empty.
func (i Injection) Source() string {
	switch {
	case i.By == "":
		return ""
	case i.Name == "":
		return "a " + i.By
	}
	return i.By + " " + i.Name
}

// Note is the part of a claim that goes behind the value.
func (i Injection) Note() string {
	switch {
	case i.Field == "container":
		return ", in a container that the workload does not have"
	case i.By != "":
		return ", set by " + i.Source() + " and not by the workload"
	case i.Changed:
		return ", which is not the value that the workload sets"
	}
	return ", not set by the workload"
}

// InjectedNote is the note for one field of a container, or "".
func InjectedNote(obs []model.Observation, pod model.ResourceRef, container, field string) string {
	if i, ok := Injected(obs, pod, container, field); ok {
		return i.Note()
	}
	return ""
}

// InjectedRequest reports a request that makes a pod too large only because something
// added to it. What the workload asks for itself would fit.
func InjectedRequest(obs []model.Observation, pod model.ResourceRef, name, largest string) (Injection, bool) {
	var first Injection
	found := false
	own, room := resource.Quantity{}, resource.Quantity{}
	if q, err := resource.ParseQuantity(largest); err == nil {
		room = q
	}
	for _, o := range obs {
		if o.Kind != "container.spec" || o.Resource != pod || o.Payload["init"] == true {
			continue
		}
		if i, ok := Injected([]model.Observation{o}, pod, str(o.Payload, "container"), name+" request"); ok {
			if !found {
				first, found = i, true
			}
			continue
		}
		asks, _ := PayloadStringMap(o.Payload, "requests")
		if q, err := resource.ParseQuantity(asks[name]); err == nil {
			own.Add(q)
		}
	}
	return first, found && own.Cmp(room) <= 0
}

// InjectedRef reports a ConfigMap or Secret that a pod asks for and its workload does not.
func InjectedRef(obs []model.Observation, pod model.ResourceRef, kind, name string) bool {
	for _, o := range obs {
		if o.Kind != "pod.state" || o.Resource != pod {
			continue
		}
		for _, r := range PayloadMaps(o.Payload, "injected_refs") {
			if str(r, "object_kind") == kind && str(r, "object_name") == name {
				return true
			}
		}
	}
	return false
}

// Workload is the short name of what a pod belongs to, such as deployment/web, and the
// name of anything else as it is.
func Workload(obs []model.Observation, at model.ResourceRef) string {
	if at.Kind == "pod" {
		if up := OwnerChain(obs, at); len(up) > 0 {
			at = up[0]
		}
	}
	return strings.ToLower(at.Kind) + "/" + at.Name
}

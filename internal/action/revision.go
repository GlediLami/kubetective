package action

import (
	"slices"
	"strconv"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// previous is the goal when the record does not list the revisions.
const previous = "previous"

// goal is the revision that a rollback goes to. A ready pod is the only proof
// that Kubernetes keeps: a ReplicaSet without pods does not say if it ever ran.
type goal struct {
	revision string
	ready    int64
}

// changedDeployment returns the deployment to roll back, or nil. In a namespace
// it must be the one that the cause is about.
func changedDeployment(res *api.InvestigationResult, top *model.Hypothesis) *model.ResourceRef {
	subject := analyze.Subject(top, res.Incident.Target, res.Evidence, res.Observations)
	named := subject.Kind == "deployment" || res.Incident.Target.Kind == "namespace" && subject.Kind != "namespace"
	context := map[model.ResourceRef]bool{}
	for _, o := range res.Observations {
		if o.Kind == "deployment.state" && o.Payload["context"] == true {
			context[o.Resource] = true
		}
	}
	for i := range res.Changes {
		r := &res.Changes[i].Resource
		if r.Kind == "deployment" && !context[*r] && (!named || *r == subject) {
			return r
		}
	}
	return nil
}

// pickRevision prefers the newest revision with ready pods. A revision that
// fails too, or that has the same fault, is never picked.
func pickRevision(obs []model.Observation, dep model.ResourceRef, cat model.HypothesisCategory) (goal, bool) {
	list, listed := revisionsOf(obs, dep)
	if !listed {
		return pickPrevious(obs, dep, cat)
	}
	bad := badImages(obs)
	var unproven *goal
	for _, r := range list { // newest first
		n, _ := analyze.PayloadInt64(r, "revision")
		ready, _ := analyze.PayloadInt64(r, "ready_pods")
		failing, _ := r["failing"].(string)
		changes := analyze.PayloadMaps(r, "changes")
		if failing != "" || len(changes) == 0 || cat == model.CatImage && !replaces(changes, bad) {
			continue
		}
		g := goal{strconv.FormatInt(n, 10), ready}
		if ready > 0 {
			return g, true
		}
		if unproven == nil {
			unproven = &g
		}
	}
	if unproven == nil {
		return goal{}, false
	}
	return *unproven, true
}

// revisionsOf returns the earlier revisions. It is false for a record that was
// made without them.
func revisionsOf(obs []model.Observation, dep model.ResourceRef) ([]map[string]any, bool) {
	for _, o := range obs {
		if o.Kind == "deployment.state" && o.Resource == dep && o.Payload["revisions"] != nil {
			return analyze.PayloadMaps(o.Payload, "revisions"), true
		}
	}
	return nil, false
}

func pickPrevious(obs []model.Observation, dep model.ResourceRef, cat model.HypothesisCategory) (goal, bool) {
	image := false
	for _, o := range obs {
		if o.Kind != "rollout.changed" || o.Resource != dep {
			continue
		}
		if why, _ := o.Payload["previous_failing"].(string); why != "" {
			return goal{}, false
		}
		image = replaces(analyze.PayloadMaps(o.Payload, "changes"), nil)
	}
	return goal{revision: previous}, image || cat != model.CatImage
}

// badImages lists the containers whose image cannot be pulled.
func badImages(obs []model.Observation) []string {
	var out []string
	for _, o := range obs {
		name, _ := o.Payload["container"].(string)
		switch o.Payload["reason"] {
		case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull":
			if o.Kind == "container.waiting" && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// replaces reports whether the changes give every named container another image,
// or any container when none is named.
func replaces(changes []map[string]any, containers []string) bool {
	var changed []string
	for _, c := range changes {
		if name, _ := c["container"].(string); c["field"] == "image" {
			changed = append(changed, name)
		}
	}
	for _, name := range containers {
		if !slices.Contains(changed, name) {
			return false
		}
	}
	return len(changed) > 0
}

// NoRollback says why a cause that a rollback could undo has none on offer, or "".
func NoRollback(res *api.InvestigationResult) string {
	if res == nil || res.Incident == nil || len(res.Hypotheses) == 0 || !rollbackable(res.Hypotheses[0].Category) {
		return ""
	}
	top := res.Hypotheses[0]
	dep := changedDeployment(res, &top)
	if dep == nil {
		return ""
	}
	if _, ok := pickRevision(res.Observations, *dep, top.Category); ok {
		return ""
	}
	if list, listed := revisionsOf(res.Observations, *dep); listed && len(list) == 0 {
		return "deployment/" + dep.Name + " has no earlier revision to go back to"
	}
	return "no earlier revision of deployment/" + dep.Name + " is free of the same problem"
}

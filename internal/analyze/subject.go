package analyze

import (
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/hypothesis"
	"github.com/GlediLami/kubetective/internal/model"
)

var workloadKinds = []string{"pod", "deployment", "statefulset", "daemonset", "job", "cronjob"}

// Subject is the workload or the update that a hypothesis is about. That is the target, unless
// the target is a whole namespace. Then it is the workload that the ID names, or
// else the one of the first fact behind the hypothesis. It is the namespace when
// no fact is about a workload.
func Subject(h *model.Hypothesis, target model.ResourceRef, evidence []model.Evidence, obs []model.Observation) model.ResourceRef {
	if h == nil || target.Kind != "namespace" {
		return target
	}
	facts := map[string]model.ResourceRef{}
	for _, o := range obs {
		// An update is the subject when it was asked about itself. In a gitops.state
		// it is only what brought a change.
		if o.Kind != "gitops.state" {
			facts[o.ID] = o.Resource
		}
	}
	owner := ownerWorkload(obs)
	_, named := hypothesis.SplitID(h.ID)
	var first *model.ResourceRef
	for _, e := range evidence {
		if !slices.Contains(h.Evidence, e.ID) {
			continue
		}
		for _, id := range e.Facts {
			ref := facts[id]
			if model.IsUpdateKind(strings.ToLower(ref.Kind)) && ref.Name == named {
				return ref
			}
			if !slices.Contains(workloadKinds, strings.ToLower(ref.Kind)) {
				continue
			}
			found := ref
			if p := strings.Split(owner[strings.ToLower(ref.Kind)+"/"+ref.Namespace+"/"+ref.Name], "/"); len(p) == 3 {
				found = model.ResourceRef{Kind: p[0], Namespace: p[1], Name: p[2]}
			}
			if ref.Name == named {
				return found
			}
			if first == nil {
				first = &found
			}
		}
	}
	if first != nil {
		return *first
	}
	return target
}

// AtZero says that the target runs no pods because it has 0 replicas, and who
// did that when a mark shows it. That is something to know and no fault.
func AtZero(target model.ResourceRef, obs []model.Observation) string {
	for _, o := range obs {
		if o.Kind != "deployment.state" && o.Kind != "workload.state" || o.Resource != target {
			continue
		}
		want, known := PayloadInt64(o.Payload, "desired_replicas")
		left, _ := PayloadInt64(o.Payload, "replicas")
		if !known || want != 0 || left != 0 || strings.EqualFold(target.Kind, "daemonset") {
			return ""
		}
		who := OnPurpose(o)
		if who == "" {
			who = "No mark shows who set that"
		}
		return target.String() + " has 0 replicas, so it runs no pods. " + who
	}
	return ""
}

package who

import (
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// owner returns what labels and annotations say about the owner of a resource.
// The workload knows better than its pod, and the pod better than the namespace.
func owner(res *api.InvestigationResult, at model.ResourceRef, upstream string) []model.OwnerNote {
	chain := []string{}
	if upstream != "" {
		chain = append(chain, upstream)
	} else {
		chain = append(owners(res.Observations, at), at.String())
		if t := res.Incident.Target; at.Kind != "pod" {
			chain = append(chain, t.String())
		}
	}
	ns := at.Namespace
	if p := strings.Split(upstream, "/"); len(p) == 3 {
		ns = p[1]
	}
	for _, id := range chain {
		if notes := notesOn(res.Observations, func(r model.ResourceRef) bool { return r.String() == id }); notes != nil {
			return notes
		}
	}
	return notesOn(res.Observations, func(r model.ResourceRef) bool { return r.Kind == "namespace" && r.Name == ns })
}

func notesOn(obs []model.Observation, is func(model.ResourceRef) bool) []model.OwnerNote {
	var out []model.OwnerNote
	for _, o := range obs {
		if o.Kind != "resource.contact" || !is(o.Resource) {
			continue
		}
		for _, c := range analyze.PayloadMaps(o.Payload, "contacts") {
			key, _ := c["key"].(string)
			value, _ := c["contact"].(string)
			if key != "" && value != "" {
				out = append(out, model.OwnerNote{Key: key, Value: value, From: o.Resource.String()})
			}
		}
	}
	return out
}

// owners walks from a pod up to its workload and returns the highest first.
func owners(obs []model.Observation, at model.ResourceRef) []string {
	var out []string
	for range 3 {
		i := slices.IndexFunc(obs, func(o model.Observation) bool {
			return o.Kind == "resource.owner" && o.Resource.Name == at.Name && o.Resource.Namespace == at.Namespace && strings.EqualFold(o.Resource.Kind, at.Kind)
		})
		if i < 0 {
			break
		}
		kind, _ := obs[i].Payload["owner_kind"].(string)
		name, _ := obs[i].Payload["owner_name"].(string)
		at = model.ResourceRef{Kind: strings.ToLower(kind), Namespace: at.Namespace, Name: name}
		out = append([]string{at.String()}, out...)
	}
	return out
}

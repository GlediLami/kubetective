package scan

import (
	"fmt"
	"slices"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// nodeSymptoms are causes that a node can give to every pod on it. The status of
// the node often shows nothing of a slow disk or a broken network.
var nodeSymptoms = []model.HypothesisCategory{model.CatProbe, model.CatCPU, model.CatContainerStart}

func nodeOf(res *api.InvestigationResult, pod model.ResourceRef) string {
	for _, o := range res.Observations {
		if n, _ := o.Payload["node"].(string); o.Kind == "pod.state" && o.Resource == pod && n != "" {
			return n
		}
	}
	return ""
}

// shareNode takes the owner out of the answer for workloads that have the same
// symptom on the same node, and returns a note for each such node.
// A workload that restarted once counts too: a node that was slow for a minute shows
// only in such restarts.
func shareNode(items []*Item) []string {
	type place struct {
		node string
		cat  model.HypothesisCategory
	}
	at := map[place][]*Item{}
	var order []place
	for _, it := range items {
		p := place{it.node, it.Category}
		if it.node == "" || it.Who == nil && it.Status != statusRestarted || !slices.Contains(nodeSymptoms, it.Category) {
			continue
		}
		if at[p] == nil {
			order = append(order, p)
		}
		at[p] = append(at[p], it)
	}
	var notes []string
	for _, p := range order {
		if len(at[p]) < 2 {
			continue
		}
		var names []string
		for _, it := range at[p] {
			names = append(names, it.Target.String())
			if it.Who == nil {
				continue // it is fine again, so nobody has to act
			}
			if it.Who.Side == model.SideWorkload || it.Who.Side == model.SideUnclear {
				who := *it.Who
				who.Side, who.Resource = model.SideUnclear, ""
				who.Reason = fmt.Sprintf("%d workloads on node %s have the same symptom. Look at the node first.", len(at[p]), p.node)
				it.Who = &who
				it.Next = "look at node " + p.node + " first"
				if nameRE.MatchString(p.node) {
					it.Next += ": kubectl describe node " + p.node
				}
				it.nextNoLog = it.Next
			}
		}
		slices.Sort(names)
		notes = append(notes, fmt.Sprintf("the same symptom on one node, so look at node %s first: %s", p.node, some(names, maxExamples)))
	}
	return notes
}

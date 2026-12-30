package scan

import (
	"fmt"
	"slices"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/together"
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

// sharesTrait are the groups that say where to look first, and not why.
func sharesTrait(g *Group) bool { return g != nil && kindWords[g.Kind] != "" }

// shareNode takes the owner out of the answer for workloads whose symptom can come
// from what they share. A group answers for its members. For two workloads on one
// node that are in no group it returns a note.
// A workload that restarted and is ready again counts too: a node that was slow for a minute shows
// only in such restarts.
func shareNode(items []*Item, groups []Group) []string {
	of, nodes := map[string]*Group{}, map[string]bool{}
	for i := range groups {
		g := &groups[i]
		nodes[g.Name] = nodes[g.Name] || g.Kind == together.Node
		for _, w := range g.Workloads {
			of[w] = g
		}
	}
	type place struct {
		node string
		cat  model.HypothesisCategory
	}
	at := map[place][]*Item{}
	var order []place
	for _, it := range items {
		if it.Who == nil && it.back == nil || !slices.Contains(nodeSymptoms, it.Category) {
			continue
		}
		if g := of[it.Target.String()]; sharesTrait(g) {
			it.lookFirst(g.Who.Side, groupReason(g), g.Next)
		}
		p := place{it.node, it.Category}
		if it.node == "" {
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
			if sharesTrait(of[it.Target.String()]) {
				continue
			}
			names = append(names, it.Target.String())
			it.lookFirst(model.SideUnclear, fmt.Sprintf("%d workloads on node %s have the same symptom. Look at the node first.", len(at[p]), p.node), together.NextForNode(p.node))
		}
		if len(names) < 2 || nodes[p.node] {
			continue // the group says it already
		}
		slices.Sort(names)
		notes = append(notes, fmt.Sprintf("the same symptom on one node, so look at node %s first: %s. Next: kubetective investigate node/%s", p.node, some(names, maxExamples), p.node))
	}
	return notes
}

func groupReason(g *Group) string {
	if g.Who.Side != model.SideUnclear {
		return g.Who.Reason
	}
	return fmt.Sprintf("%d broken workloads share the %s %s. Look there first.", len(g.Workloads), kindWords[g.Kind], g.Name)
}

// lookFirst replaces an answer that a shared problem can explain. The other sides
// stay, because they rest on a fact of their own. The next step is that of the group:
// work on the workload itself would be in vain.
func (it *Item) lookFirst(side model.Side, reason, next string) {
	if it.Who == nil { // it is fine again, so nobody has to act
		return
	}
	if it.Who.Side != model.SideWorkload && it.Who.Side != model.SideUnclear {
		return
	}
	who := *it.Who
	who.Side, who.Resource, who.Reason = side, "", reason
	it.Who = &who
	it.Next, it.nextNoLog = next, next
}

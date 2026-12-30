package analyze

import (
	"fmt"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// WithoutPast is WithoutLeftovers, and leaves out the nodes that only those pods were on
// too. Such a node can still have its problem, but not this workload. The note names it.
func WithoutPast(target model.ResourceRef, obs []model.Observation) (kept []model.Observation, note string, again map[string]string) {
	kept, note, again = WithoutLeftovers(target, obs)
	stays := map[string]bool{}
	pods := map[string]bool{}
	for _, o := range kept {
		// A pod that failed by its own limit has no fault of the node to show.
		if o.Kind == "pod.state" && again[o.Resource.String()] == "" && !EvictedByOwnLimit(str(o.Payload, "reason"), str(o.Payload, "message")) {
			stays[str(o.Payload, "node")], pods[o.Resource.String()] = true, true
		}
	}
	if target.Kind == "node" {
		stays[target.Name] = true
	}
	past := map[string][]string{} // node to the pods that it ended
	var nodes []string
	for _, o := range obs {
		n := str(o.Payload, "node")
		if o.Kind != "pod.state" || n == "" || pods[o.Resource.String()] || stays[n] {
			continue
		}
		if _, ok := past[n]; !ok {
			nodes, past[n] = append(nodes, n), nil
		}
		if o.Payload["ended_by_node"] == true {
			past[n] = append(past[n], o.Resource.Name)
		}
	}
	if len(nodes) == 0 {
		return kept, note, again
	}
	for _, n := range nodes {
		if bad := troubles(obs, n); len(bad) > 0 && len(past[n]) > 0 {
			note += fmt.Sprintf(". %s ended on node %s, which %s now. Next: kubetective investigate node/%s", podNames(past[n]), n, strings.Join(bad, " and "), n)
		}
	}
	return slices.DeleteFunc(slices.Clone(kept), func(o model.Observation) bool {
		_, gone := past[o.Resource.Name]
		return o.Resource.Kind == "node" && gone
	}), note, again
}

func podNames(pods []string) string {
	const most = 3
	if len(pods) == 1 {
		return "Pod " + pods[0]
	} else if len(pods) > most {
		return fmt.Sprintf("Pods %s and %d more", strings.Join(pods[:most], ", "), len(pods)-most)
	}
	return "Pods " + strings.Join(pods, ", ")
}

// troubles are the problems that a node reports, in the words of a scan.
func troubles(obs []model.Observation, node string) (out []string) {
	for _, o := range obs {
		if o.Resource.Kind != "node" || o.Resource.Name != node {
			continue
		}
		typ, said := str(o.Payload, "type"), ""
		if NodeDown(o) {
			said = "is not ready"
		} else if o.Kind == "node.condition" && strings.HasSuffix(typ, "Pressure") && o.Payload["status"] == "True" {
			said = "reports " + typ
		}
		if said != "" && !slices.Contains(out, said) {
			out = append(out, said)
		}
	}
	return out
}

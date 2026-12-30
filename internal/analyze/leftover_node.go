package analyze

import (
	"fmt"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// WithoutPast is WithoutLeftovers, and leaves out the nodes that say nothing about what is
// wrong now: those that only leftovers were on, and those of a workload that ends its own
// pods. Such a node can still have its problem, and the note names it.
func WithoutPast(target model.ResourceRef, obs []model.Observation) (kept []model.Observation, note string, again map[string]Again) {
	kept, note, again = WithoutLeftovers(target, obs)
	own := map[string]bool{} // workloads that end their own pods, by their pods' owner
	for _, o := range kept {
		if again[o.Resource.String()].Text != "" && endsItself(o, true) {
			own[ownerOf(o)] = true
		}
	}
	stays := map[string]bool{target.Name: target.Kind == "node"}
	pods := map[string]bool{}
	for _, o := range kept {
		if o.Kind != "pod.state" {
			continue
		}
		pods[o.Resource.String()] = true
		up := str(o.Payload, "phase") == "Running" && str(o.Payload, "unready_since") == ""
		if !endsItself(o, again[o.Resource.String()].Text != "") && !(up && own[ownerOf(o)]) {
			stays[str(o.Payload, "node")] = true
		}
	}
	past := map[string][]string{} // node to the pods that it ended
	var nodes []string
	evicted := evictions(obs)
	for _, o := range obs {
		n := str(o.Payload, "node")
		if o.Kind != "pod.state" || n == "" || stays[n] {
			continue
		}
		if _, ok := past[n]; !ok {
			nodes, past[n] = append(nodes, n), nil
		}
		msg, byEvent := evicted[o.Resource]
		byNode := o.Payload["ended_by_node"] == true || isOver(o) && byEvent && !EvictedByOwnLimit(msg)
		if byNode && !pods[o.Resource.String()] {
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

// endsItself reports a failed pod, or the lost ones of a workload, that no node ended. The
// kubelet can name a pod as the one that filled its node, and that is its own doing too. An
// exit code says that only when it comes again and again: a full disk can cause one.
func endsItself(o model.Observation, again bool) bool {
	return OwnEviction(str(o.Payload, "reason"), str(o.Payload, "message")) || again && str(o.Payload, "own_fault") == FaultCrash
}

func ownerOf(o model.Observation) string {
	if o.Kind == "pods.lost" {
		return strings.ToLower(o.Resource.Kind) + "/" + o.Resource.Name
	}
	return strings.ToLower(str(o.Payload, "owner_kind")) + "/" + str(o.Payload, "owner_name")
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

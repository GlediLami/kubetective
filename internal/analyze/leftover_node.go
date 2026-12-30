package analyze

import (
	"fmt"
	"slices"
	"strings"
	"time"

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
	for _, o := range obs {
		n := str(o.Payload, "node")
		if o.Kind != "pod.state" || n == "" || stays[n] {
			continue
		}
		if _, ok := past[n]; !ok {
			nodes, past[n] = append(nodes, n), nil
		}
		if o.Payload["ended_by_node"] == true && !pods[o.Resource.String()] {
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

// AlsoFails says that a workload fails by a limit of its own too, when the first cause is
// its node. The node ends the loop with everything else on it, so the time counts from the
// last failure. When the node is well again, the loop goes on.
func AlsoFails(top *model.Hypothesis, obs []model.Observation) string {
	if top == nil || top.Category != model.CatNodeDown && top.Category != model.CatNode || BlamesConsumer(top.Claim) {
		return ""
	}
	up := ownerWorkload(obs)
	fails, said := map[string][]Fail{}, map[string]string{}
	var order []string
	for _, o := range obs {
		msg := str(o.Payload, "message")
		if str(o.Payload, "reason") != "Evicted" || !EvictedByOwnLimit(msg) {
			continue
		}
		if l, ok := LostPods(o); ok {
			return ownLoop(l.N, o.Resource.String(), l.Last, msg)
		}
		ago, ok := failedAgo(o)
		if !ok {
			continue
		}
		w := up[strings.ToLower(o.Resource.Kind)+"/"+o.Resource.Namespace+"/"+o.Resource.Name]
		if w == "" {
			w = o.Resource.String()
		}
		if fails[w] == nil {
			order, said[w] = append(order, w), msg
		}
		born, _ := PayloadInt64(o.Payload, "created_seconds")
		stopped, _ := PayloadInt64(o.Payload, "stopped_seconds")
		fails[w] = append(fails[w], Fail{Born: time.Duration(born) * time.Second, Stopped: time.Duration(stopped) * time.Second, Ago: ago})
	}
	for _, w := range order {
		if s := OwnLoop(w, fails[w], said[w]); s != "" {
			return s
		}
	}
	return ""
}

// OwnLoop is what to say when the pods of a workload failed one after the other by a limit
// of their own, up to the last one. message is the text of the kubelet.
func OwnLoop(workload string, fails []Fail, message string) string {
	if len(fails) == 0 {
		return ""
	}
	last := slices.MinFunc(fails, func(a, b Fail) int { return int(a.Ago - b.Ago) }).Ago
	since := slices.Clone(fails)
	for i, f := range since {
		since[i] = Fail{f.Born - last, f.Stopped - last, f.Ago - last}
	}
	if l, yes := KeepsFailing(since); yes {
		return ownLoop(l.N, workload, last, message)
	}
	return ""
}

func ownLoop(n int, workload string, last time.Duration, message string) string {
	when := "less than a minute"
	if last >= time.Minute {
		when = Age(last)
	}
	return fmt.Sprintf("%s also keeps failing by its own limit, and the node is not the reason for that. %d of its pods were evicted one after the other, the last one %s ago: %q", workload, n, when, strings.TrimSpace(message))
}

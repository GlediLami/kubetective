package scheduling

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
)

var shortRE = regexp.MustCompile(`Insufficient ([\w./-]+[\w])`)

func claimFor(why, msg, noScaleUp string) string {
	if why == "" {
		why = msg
	}
	claim := "Pod cannot be scheduled: " + why
	if noScaleUp != "" {
		claim += ". The cluster autoscaler adds no node: " + analyze.Short(strings.TrimPrefix(noScaleUp, "pod didn't trigger scale-up: "), 160)
	}
	return claim
}

// cause turns the comparison of the pod with every node into one reason, and the
// facts behind it. It is empty when the comparison does not explain the message
// of the scheduler, which knows more rules than these.
func cause(p map[string]any, msg string) (why, label string) {
	if p == nil {
		return "", ""
	}
	if gates := analyze.PayloadStrings(p, "gates"); len(gates) > 0 {
		g := strings.Join(gates, ", ")
		return "it waits for the scheduling gate " + g + ", which another controller has to remove", "scheduling gate: " + g
	}
	num := func(k string) int64 { n, _ := analyze.PayloadInt64(p, k); return n }
	nodes, matching, candidates := num("nodes"), num("matching"), num("candidates")
	selector, _ := p["selector"].(string)
	that := "no node"
	if selector != "" {
		that = "no node with " + selector
	}
	if matching == 0 {
		if selector == "" {
			return "", ""
		}
		return fmt.Sprintf("none of the %d nodes has the labels it asks for (%s)", nodes, selector), "0 nodes match " + selector
	}
	for _, r := range analyze.PayloadMaps(p, "resources") {
		name, _ := r["name"].(string)
		want, _ := r["request"].(string)
		largest, _ := r["largest"].(string)
		offered, _ := analyze.PayloadInt64(r, "offered_by")
		switch {
		case r["too_large"] != true:
		case offered == 0:
			return fmt.Sprintf("%s offers %s. Either there is no such device, or its device plugin does not run", that, name),
				fmt.Sprintf("%s is allocatable on 0 of %d nodes", name, matching)
		default:
			return fmt.Sprintf("it asks for %s of %s, and the largest node has %s", want, name, largest),
				fmt.Sprintf("%s: request %s, largest node %s", name, want, largest)
		}
	}
	if candidates == 0 {
		return "no single node is large enough for all of its requests together", fmt.Sprintf("0 of %d nodes fit all requests", matching)
	}
	fit := fmt.Sprintf("%d of %d nodes fit", candidates, nodes)
	cordoned, open := num("cordoned"), num("open")
	taints := analyze.PayloadMaps(p, "untolerated")
	if open == 0 {
		var reasons []string
		if cordoned > 0 {
			reasons = append(reasons, "is cordoned ("+strings.Join(analyze.PayloadStrings(p, "cordoned_nodes"), ", ")+")")
		}
		for _, t := range taints {
			taint, _ := t["taint"].(string)
			reasons = append(reasons, "has the taint "+taint+", which the pod does not tolerate")
		}
		if len(reasons) == 0 {
			return "", ""
		}
		return "every node that fits " + strings.Join(reasons, ", or "), fit + ", and every one of them " + strings.Join(reasons, ", or ")
	}
	if ports := analyze.PayloadStrings(p, "host_ports"); len(ports) > 0 && strings.Contains(msg, "free ports") {
		by := "another pod"
		if h := analyze.PayloadStrings(p, "port_holders"); len(h) > 0 {
			by = strings.Join(h, ", ")
		}
		return fmt.Sprintf("the host port %s it asks for is already used by %s", strings.Join(ports, ", "), by), fmt.Sprintf("%s, and their host port %s is taken", fit, strings.Join(ports, ", "))
	}
	// The nodes that are left are full. Only the scheduler knows how full.
	for _, m := range shortRE.FindAllStringSubmatch(msg, -1) {
		for _, r := range analyze.PayloadMaps(p, "resources") {
			if r["name"] != m[1] {
				continue
			}
			want, _ := r["request"].(string)
			if holders := analyze.PayloadStrings(p, "holders"); len(holders) > 0 {
				return fmt.Sprintf("every %s is in use, by %s", m[1], strings.Join(holders, ", ")), fmt.Sprintf("%s, and %s is used up there", fit, m[1])
			}
			return fmt.Sprintf("the nodes that fit have less than %s of %s left", want, m[1]), fmt.Sprintf("%s, and %s is used up there", fit, m[1])
		}
	}
	return "", ""
}

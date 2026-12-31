package scheduling

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/GlediLami/kubetective/internal/analyze"
)

var otherRules = []struct {
	re   *regexp.Regexp
	text string
}{
	{regexp.MustCompile(`(\d+) node\(s\) didn't match pod anti-affinity rules`), "its anti-affinity does not allow it next to a pod that already runs on every free node. It needs more nodes, or a softer rule"},
	{regexp.MustCompile(`(\d+) node\(s\) didn't match pod affinity rules`), "its affinity asks for a pod to run next to, and no free node has one"},
	{regexp.MustCompile(`(\d+) node\(s\) had volume node affinity conflict`), "its volume exists in one place only, and no free node is there"},
	{regexp.MustCompile(`(\d+) node\(s\) didn't match pod topology spread constraints`), "its topology spread constraints do not allow another pod on any free node"},
}

var portsRE = regexp.MustCompile(`(\d+) node\(s\) didn't have free ports`)

// count reads on how many nodes the scheduler saw a problem.
func count(re *regexp.Regexp, msg string) int64 {
	m := re.FindStringSubmatch(msg)
	if m == nil {
		return -1
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	return n
}

// readable turns 10182740Ki into 9.7Gi.
func readable(name, q string) string {
	v, err := resource.ParseQuantity(q)
	if err != nil || (name != "memory" && !strings.Contains(name, "storage")) || v.Value() < 1<<30 {
		return q
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(v.Value())/(1<<30)), ".0") + "Gi"
}

var shortRE = regexp.MustCompile(`Insufficient ([\w./-]+[\w])`)

func claimFor(why, msg, noScaleUp string) string {
	if why == "" {
		why = msg
	}
	claim := "Pod cannot be scheduled: " + why
	if why == "" {
		claim = "The pod has no node, and no scheduler has said why"
	}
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
	if claim, where := analyze.VolumeElsewhere(p); claim != "" {
		return fmt.Sprintf("claim %s lives on %s, and the pod asks for a node with %s, so no node fits both", claim, where, selector),
			fmt.Sprintf("the volume of claim %s exists only on %s, and no node with %s is one of them", claim, where, selector)
	}
	for _, r := range analyze.PayloadMaps(p, "resources") {
		name, _ := r["name"].(string)
		want, _ := r["request"].(string)
		largest, _ := r["largest"].(string)
		largest = readable(name, largest)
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
	if ports := analyze.PayloadStrings(p, "host_ports"); len(ports) > 0 && count(portsRE, msg) >= max(open, 1) {
		if t := analyze.PayloadStrings(p, "taken_ports"); len(t) > 0 {
			ports = t
		}
		by := "another pod"
		if h := analyze.PayloadStrings(p, "port_holders"); len(h) > 0 {
			by = strings.Join(h, ", ")
		}
		return fmt.Sprintf("the host port %s it asks for is already used by %s", strings.Join(ports, ", "), by), fmt.Sprintf("%s, and their host port %s is taken", fit, strings.Join(ports, ", "))
	}
	// Rules that only the scheduler checks. They explain the pod when they hold on
	// every node that is left.
	for _, r := range otherRules {
		if m := r.re.FindStringSubmatch(msg); m != nil {
			if n, _ := strconv.ParseInt(m[1], 10, 64); n >= open {
				return r.text, fit + ", and all that are free break this rule"
			}
		}
	}
	// The nodes that are left are full. Only the scheduler knows how full.
	for _, m := range shortRE.FindAllStringSubmatch(msg, -1) {
		if n := count(regexp.MustCompile(`(\d+) Insufficient `+regexp.QuoteMeta(m[1])), msg); n < open {
			continue // true for some of the nodes only
		}
		for _, r := range analyze.PayloadMaps(p, "resources") {
			if r["name"] != m[1] {
				continue
			}
			want, _ := r["request"].(string)
			if holders := analyze.PayloadStrings(p, "holders"); len(holders) > 0 {
				if want != "1" {
					return fmt.Sprintf("it asks for %s of %s, and no node has that many free. In use by %s", want, m[1], strings.Join(holders, ", ")), fmt.Sprintf("%s, and too little %s is free there", fit, m[1])
				}
				return fmt.Sprintf("every %s is in use, by %s", m[1], strings.Join(holders, ", ")), fmt.Sprintf("%s, and %s is used up there", fit, m[1])
			}
			return fmt.Sprintf("the nodes that fit have less than %s of %s left", want, m[1]), fmt.Sprintf("%s, and %s is used up there", fit, m[1])
		}
	}
	return "", ""
}

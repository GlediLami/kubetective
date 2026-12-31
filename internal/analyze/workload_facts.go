package analyze

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/redact"
)

// StuckAfter is how many seconds a load balancer may take to get an address.
const StuckAfter = 120

// PayloadMaps reads a list of objects, live or decoded from JSON.
func PayloadMaps(p map[string]any, key string) []map[string]any {
	switch l := p[key].(type) {
	case []map[string]any:
		return l
	case []any:
		var out []map[string]any
		for _, x := range l {
			if m, ok := x.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// PayloadStrings reads a list of strings, live or decoded from JSON.
func PayloadStrings(p map[string]any, key string) []string {
	switch l := p[key].(type) {
	case []string:
		return l
	case []any:
		var out []string
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// ReplicaFailure returns the condition of a Deployment that cannot create
// pods, or nil.
func ReplicaFailure(o model.Observation) map[string]any {
	if o.Payload["context"] == true {
		return nil
	}
	for _, c := range PayloadMaps(o.Payload, "conditions") {
		if str(c, "type") == "ReplicaFailure" && str(c, "status") == "True" {
			return c
		}
	}
	return nil
}

// NodeDown reports a node that does not say it is ready.
func NodeDown(o model.Observation) bool {
	s := str(o.Payload, "status")
	return o.Kind == "node.condition" && str(o.Payload, "type") == "Ready" && s != "" && s != "True"
}

// OnlyDownNodes reports a pod that fits no node but some that do not report. The
// taint on them is what Kubernetes makes of that.
func OnlyDownNodes(o model.Observation) bool {
	open, _ := PayloadInt64(o.Payload, "open")
	cordoned, _ := PayloadInt64(o.Payload, "cordoned")
	candidates, _ := PayloadInt64(o.Payload, "candidates")
	taints := PayloadMaps(o.Payload, "untolerated")
	for _, t := range taints {
		if name := str(t, "taint"); !strings.HasPrefix(name, "node.kubernetes.io/unreachable") && !strings.HasPrefix(name, "node.kubernetes.io/not-ready") {
			return false
		}
	}
	return o.Kind == "scheduling.nodes" && candidates > 0 && open == 0 && cordoned == 0 && len(taints) > 0
}

// VolumeElsewhere names the claim whose volume exists only on nodes that the pod does not
// ask for, and those nodes.
func VolumeElsewhere(p map[string]any) (claim, where string) {
	nodes := PayloadStrings(p, "volume_nodes")
	if claim = str(p, "claim"); claim == "" || len(nodes) == 0 {
		return "", ""
	}
	where = "node " + nodes[0]
	if len(nodes) > 1 {
		where = "nodes " + strings.Join(nodes, ", ")
	}
	if n, _ := PayloadInt64(p, "volume_node_count"); n > int64(len(nodes)) {
		where += fmt.Sprintf(" and %d more", n-int64(len(nodes)))
	}
	return claim, where
}

// LoadBalancerPending reports a load balancer that should have an address by now.
func LoadBalancerPending(o model.Observation) bool {
	age, _ := PayloadInt64(o.Payload, "age_seconds")
	return o.Kind == "loadbalancer.state" && o.Payload["assigned"] == false && age >= StuckAfter
}

// NotStarted lists the pods that have no started container yet. An event such
// as FailedMount stays in the window after the pod came up, so only these pods
// are still broken because of it.
func NotStarted(obs []model.Observation) map[string]bool {
	out := map[string]bool{}
	for _, o := range obs {
		if o.Kind == "pod.state" && str(o.Payload, "phase") == "Pending" {
			out[o.Resource.String()] = true
		}
	}
	return out
}

var (
	errorRE = regexp.MustCompile(`(?i)error|exception|fatal|panic|fail|refused|denied|cannot|can't|unable|not found|no such|missing|invalid|undefined`)
	// noErrorRE matches lines that name errors to say there were none.
	noErrorRE = regexp.MustCompile(`(?i)\b(0|no) (errors?|failures?)\b|\berr(or)?=(nil|null|none|"")|"?level"?[=:] ?"?(info|debug|trace)`)
)

// ErrorLine picks the line of a log snippet that most likely says why the
// process ended: a Go panic, or else the last line that reads like an error.
// ok is false when no line does.
func ErrorLine(o model.Observation) (line string, ok bool) {
	line, ok = errorLine(o)
	return CleanLine(line), ok
}

func errorLine(o model.Observation) (line string, ok bool) {
	for _, l := range PayloadStrings(o.Payload, "lines") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "panic:") {
			return l, true
		}
		if errorRE.MatchString(l) && !noErrorRE.MatchString(l) {
			line, ok = l, true
		}
	}
	return line, ok
}

// SaysNoError reports a line that names an error to say there was none.
func SaysNoError(line string) bool { return noErrorRE.MatchString(line) }

// LastLine returns the last line of a log snippet that is not empty.
func LastLine(o model.Observation) string {
	lines := PayloadStrings(o.Payload, "lines")
	for i := len(lines) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(lines[i]); s != "" {
			return CleanLine(s)
		}
	}
	return ""
}

// maxMessage bounds a message of a controller or a log. A list of allowed values at
// its end still fits.
const maxMessage = 240

// CleanLine removes secrets and addresses from a log line or a message and shortens it.
func CleanLine(s string) string { return ShortMessage(redact.Scrub(s), maxMessage) }

// Message is CleanLine for the words of Kubernetes, where addresses may stay.
func Message(s string) string { return ShortMessage(strings.TrimSpace(s), maxMessage) }

// ShortMessage cuts a message to n characters, in the middle. It begins with the
// object, and the reason stands at the end, because each layer of a program puts its
// own words in front of the error.
func ShortMessage(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	r := []rune(redact.Credentials(s)) // a half of a password looks like nothing
	if len(r) <= n {
		return string(r)
	}
	const gap = " … "
	front := n * 2 / 5
	back := len(r) - (n - front - len([]rune(gap)))
	// Whole words, unless one word fills the text.
	if i := lastSpace(r[:front+1]); i > front/2 {
		front = i
	}
	if i := slices.Index(r[back-1:], ' '); i >= 0 && i < n/4 {
		back += i
	}
	return strings.TrimSpace(string(r[:front])) + gap + strings.TrimSpace(string(r[back:]))
}

func lastSpace(r []rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if r[i] == ' ' {
			return i
		}
	}
	return -1
}

// Short cuts the end of a text. For messages there is ShortMessage.
func Short(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

var gitHashRE = regexp.MustCompile(`\b([0-9a-f]{8})(?:[0-9a-f]{32}|[0-9a-f]{56})\b`)

// ShortRevision cuts Git hashes as git does. A long one looks like a secret, and
// redaction would take it out.
func ShortRevision(s string) string { return Short(gitHashRE.ReplaceAllString(s, "$1"), 40) }

// RolloutText says in words what a rollout changed.
func RolloutText(o model.Observation) string {
	rev, _ := PayloadInt64(o.Payload, "revision")
	return fmt.Sprintf("rollout of revision %d changed %s", rev, ChangeText(o))
}

// ChangeText lists the changes of a rollout or of a commit.
func ChangeText(o model.Observation) string {
	var parts []string
	for _, c := range PayloadMaps(o.Payload, "changes") {
		field, of := str(c, "field"), ""
		if name := str(c, "container"); name != "" {
			of = " of " + name
		} else if p := str(c, "path"); p != "" {
			of = " (" + p + ")"
		}
		from, to := str(c, "from"), str(c, "to")
		switch {
		case field == "config key":
			parts = append(parts, fmt.Sprintf("key %s of ConfigMap %s", str(c, "key"), str(c, "configmap")))
		case field == "image":
			parts = append(parts, fmt.Sprintf("image%s: %s to %s", of, str(c, "image_from"), str(c, "image_to")))
		case field == "env":
			parts = append(parts, fmt.Sprintf("env %s%s", str(c, "env"), of))
		case from != "" || to != "":
			parts = append(parts, fmt.Sprintf("%s%s: %s to %s", field, of, from, to))
		default:
			parts = append(parts, field+of)
		}
	}
	return strings.Join(parts, ", ")
}

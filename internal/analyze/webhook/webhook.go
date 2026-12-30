// Package webhook reads the facts about an admission webhook that cannot answer.
// The scan reports it as a risk, and createblocked uses it as the cause when pods
// are refused already.
package webhook

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

// Problem is a webhook that cannot answer.
type Problem struct {
	Name    string
	Config  model.ResourceRef
	Service model.ResourceRef
	Why     string // "its Service policy/hook has no ready endpoints (...)"
	Blocks  string // what it matches, in a sentence without a full stop
	// Fails is set when the API server refuses what the webhook matches. Without
	// it the API server waits for the answer and goes on.
	Fails bool
	// Pods is set when it matches pods or what makes pods, in some namespace.
	Pods    bool
	OwnPods bool // it also matches the pods that have to answer
	Leases  bool // it matches the sign of life of the nodes
	Timeout int64
}

const maxRules = 4

// Read returns the problem of a webhook.state fact, or false when it has none.
func Read(o model.Observation) (Problem, bool) {
	str := func(k string) string { s, _ := o.Payload[k].(string); return s }
	if o.Kind != "webhook.state" || str("problem") == "" {
		return Problem{}, false
	}
	p := Problem{Name: str("webhook"), Config: o.Resource, Fails: o.Payload["fail"] == true,
		OwnPods: o.Payload["own_pods"] == true, Leases: o.Payload["node_leases"] == true}
	p.Timeout, _ = analyze.PayloadInt64(o.Payload, "timeout_seconds")
	at := str("service_namespace") + "/" + str("service")
	if str("service") != "" {
		p.Service = model.ResourceRef{Kind: "service", Namespace: str("service_namespace"), Name: str("service")}
	}
	until := str("ca_not_after")
	if t, err := time.Parse(time.RFC3339, until); err == nil {
		until = t.UTC().Format("2006-01-02 15:04 UTC")
	}
	switch str("problem") {
	case "missing":
		p.Why = "its Service " + at + " does not exist"
	case "endpoints":
		p.Why = "its Service " + at + " has no ready endpoints"
		if pod := str("failing_pod"); pod != "" {
			p.Why += fmt.Sprintf(" (pod %s: %s)", pod, str("failing_reason"))
		} else if ref := strings.Split(str("scaled_down"), "/"); len(ref) == 3 {
			p.Why += fmt.Sprintf(" (%s/%s is scaled to 0)", ref[0], ref[2])
		} else if n, known := analyze.PayloadInt64(o.Payload, "pods"); known && n == 0 {
			p.Why += " (it has no pods)"
		}
	case "ca-expired":
		p.Why = "the CA certificate in its configuration expired on " + until
	case "certificate-expired":
		p.Why = "its Certificate " + str("certificate") + " expired on " + until
	default:
		return Problem{}, false
	}
	hit, seen := analyze.PayloadInt64(o.Payload, "namespaces_hit")
	p.Pods = len(analyze.PayloadStrings(o.Payload, "stops")) > 0 && (!seen || hit > 0)
	p.Blocks = blocks(o, hit, seen)
	return p, true
}

func blocks(o model.Observation, hit int64, seen bool) string {
	str := func(k string) string { s, _ := o.Payload[k].(string); return s }
	var rules []string
	for _, r := range analyze.PayloadMaps(o.Payload, "rules") {
		ops := strings.Join(analyze.PayloadStrings(r, "operations"), ", ")
		what := analyze.PayloadStrings(r, "matches")
		if len(what) > maxRules {
			what = append(slices.Clone(what[:maxRules]), fmt.Sprintf("%d more", len(what)-maxRules))
		}
		if ops == "*" {
			ops = "every operation"
		}
		s := ops + " of " + strings.NewReplacer("*/*.*", "everything", "*.*", "everything").Replace(strings.Join(what, ", "))
		if !slices.Contains(rules, s) {
			rules = append(rules, s)
		}
	}
	if len(rules) > maxRules {
		rules = append(rules[:maxRules], fmt.Sprintf("%d more rules", len(rules)-maxRules))
	}
	out := strings.Join(rules, "; ")
	if out == "" {
		out = "nothing, because it has no rules"
	}
	if all, _ := analyze.PayloadInt64(o.Payload, "namespaces_seen"); seen && all > 1 {
		out += fmt.Sprintf(", in %d of %d namespaces", hit, all)
	}
	if s := str("namespace_selector"); s != "" {
		out += ", namespaceSelector " + s
	}
	if s := str("object_selector"); s != "" {
		out += ", objectSelector " + s
	}
	if c := analyze.PayloadStrings(o.Payload, "match_conditions"); len(c) > 0 {
		out += ", only when its matchConditions hold (" + strings.Join(c, ", ") + ")"
	}
	return out
}

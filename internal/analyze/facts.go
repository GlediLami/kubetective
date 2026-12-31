package analyze

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/GlediLami/kubetective/internal/model"
)

// Facts that more than one analyzer reads. They live here so two analyzers
// that argue about the same pod (a failing probe and the CPU limit behind it)
// cannot disagree about what was observed.

// StartupGrace is how long a pod may stay not-ready before that counts as a
// symptom. Every healthy rollout passes through these states.
const StartupGrace = 60

// RunStuckAfter is how long, in seconds, a run has to go on before it counts as stuck.
const RunStuckAfter = 180

// str reads a string payload field.
func str(p map[string]any, key string) string {
	s, _ := p[key].(string)
	return s
}

// Symptom is something visibly wrong, with no claim about the cause.
type Symptom struct {
	Resource model.ResourceRef
	Text     string

	fact string // the id of the observation
}

// ClosedGates returns the readiness gates that keep a pod from being ready. A
// load balancer needs a moment to open one, so a young pod has none.
func ClosedGates(o model.Observation) []string {
	age, _ := PayloadInt64(o.Payload, "age_seconds")
	if o.Kind != "pod.state" || age < StartupGrace {
		return nil
	}
	return PayloadStrings(o.Payload, "closed_gates")
}

// BrokenPods reports whether a pod is visibly broken.
func BrokenPods(obs []model.Observation) bool {
	for _, s := range Symptoms(obs) {
		if s.Resource.Kind == "pod" {
			return true
		}
	}
	return false
}

// Symptoms lists what is visibly broken. The engine uses it to tell "healthy"
// from "broken, and no analyzer knows why". Order follows the observations.
func Symptoms(obs []model.Observation) []Symptom {
	young := map[string]bool{}
	starting := Startups(obs)
	for key := range starting {
		young[key] = true
	}
	pods := false
	for _, o := range obs {
		if o.Kind == "pod.state" {
			pods = true
			if age, ok := PayloadInt64(o.Payload, "age_seconds"); ok && age < StartupGrace {
				young[o.Resource.String()] = true
			}
		}
	}
	var out []Symptom
	seen := map[string]bool{}
	add := func(o model.Observation, format string, args ...any) {
		s := Symptom{Resource: o.Resource, Text: fmt.Sprintf(format, args...), fact: o.ID}
		if k := o.Resource.String() + "|" + s.Text; !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	for _, o := range obs {
		switch o.Kind {
		case "pod.state":
			if gates := ClosedGates(o); len(gates) > 0 {
				add(o, "%s waits for the readiness gate %s", o.Resource, strings.Join(gates, ", "))
			}
			switch str(o.Payload, "phase") {
			case "Failed":
				add(o, "%s failed %s", o.Resource, paren(str(o.Payload, "reason")))
			case "Pending":
				if !young[o.Resource.String()] {
					add(o, "%s is stuck in Pending", o.Resource)
				}
			}
		case "container.waiting":
			switch r := str(o.Payload, "reason"); r {
			case "", "Pending", "ContainerCreating", "PodInitializing":
				// Normal on the way up. A pod that stays here is Pending,
				// which the case above reports.
			default:
				add(o, "%s: container %s is waiting (%s)", o.Resource, str(o.Payload, "container"), r)
			}
		case "container.terminated":
			if r := str(o.Payload, "reason"); r != "Completed" {
				code, _ := PayloadInt64(o.Payload, "exit_code")
				add(o, "%s: container %s stopped (%s, exit code %d)", o.Resource, str(o.Payload, "container"), r, code)
			}
		case "container.running":
			up, timed := PayloadInt64(o.Payload, "running_seconds")
			if ready, ok := o.Payload["ready"].(bool); ok && !ready && !(timed && up < StartupGrace) && o.Payload["init"] != true && !young[o.Resource.String()] {
				add(o, "%s: container %s runs but is not ready", o.Resource, str(o.Payload, "container"))
			}
		case "deployment.state", "workload.state":
			if o.Payload["context"] == true {
				continue
			}
			desired, _ := PayloadInt64(o.Payload, "desired_replicas")
			have, counted := PayloadInt64(o.Payload, "replicas")
			age, _ := PayloadInt64(o.Payload, "age_seconds")
			if ReplicaFailure(o) != nil {
				add(o, "%s cannot create its pods", o.Resource)
			} else if counted && !pods && desired > 0 && have == 0 && age >= StartupGrace {
				add(o, "%s has no pods and wants %d", o.Resource, desired)
			}
		case "node.condition":
			if NodeDown(o) {
				add(o, "%s is not ready %s", o.Resource, paren(str(o.Payload, "reason")))
			}
		case "loadbalancer.state":
			if LoadBalancerPending(o) {
				add(o, "%s has no external address", o.Resource)
			}
		case "job.state":
			if o.Payload["failed_condition"] == true {
				add(o, "%s failed %s", o.Resource, paren(str(o.Payload, "reason")))
			}
		case "pods.lost":
			if l, _ := LostPods(o); str(o.Payload, "reason") == "" {
				add(o, "%d pods of %s failed, one after the other, and no event says why", l.N, o.Resource)
			}
		case "resource.terminating":
			add(o, "%s is stuck in Terminating", o.Resource)
		case "service.state":
			for _, p := range PayloadStrings(o.Payload, "missing_port_names") {
				add(o, "%s sends traffic to port %q, which no container has", o.Resource, p)
			}
			if ready, ok := PayloadInt64(o.Payload, "ready_endpoints"); ok && ready == 0 && !onlyStarting(o, starting) {
				add(o, "%s has no ready endpoints", o.Resource)
			}
		}
	}
	return out
}

func paren(s string) string {
	if s == "" {
		return "(no reason given)"
	}
	return "(" + s + ")"
}

// Failing reports whether a resource shows any symptom, or has failing probes.
func Failing(obs []model.Observation) map[string]bool {
	out := map[string]bool{}
	for _, s := range Symptoms(obs) {
		out[s.Resource.String()] = true
	}
	for _, o := range obs {
		if o.Kind == "event.recorded" && str(o.Payload, "reason") == "Unhealthy" {
			out[o.Resource.String()] = true
		}
	}
	return out
}

// FailingPods returns the observations that show a failing pod.
func FailingPods(obs []model.Observation) []string {
	bad := Failing(obs)
	var out []string
	for _, o := range obs {
		if (o.Resource.Kind == "pod") && bad[o.Resource.String()] && failing(o, "") {
			out = append(out, o.ID)
		}
	}
	return out
}

var probeKillRE = regexp.MustCompile(`failed (liveness|startup) probe`)

// ProbeKills returns, per pod, how often the kubelet killed a container because
// of a failed probe. The process did not crash then, whatever its exit code.
func ProbeKills(obs []model.Observation) map[string]int64 {
	out := map[string]int64{}
	for _, o := range obs {
		if probeKill(o) {
			n, _ := PayloadInt64(o.Payload, "count")
			out[o.Resource.String()] += max(n, 1)
		}
	}
	return out
}

// ProbeKill is the last time that the kubelet killed a container for its probe.
type ProbeKill struct {
	Container, Probe string
	Message          model.Observation // the newest failure of that probe, empty when none was seen
	Failures         int               // events of that probe
	Timeout          int64             // seconds that the probe waits for an answer, 0 when not recorded
}

var killedRE = regexp.MustCompile(`(?i)(?:container (\S+) )?failed (liveness|startup) probe`)

// LastProbeKills returns them per pod. A readiness probe never kills a container, so what
// it says explains no kill.
func LastProbeKills(obs []model.Observation) map[string]ProbeKill {
	at, out := map[string]time.Time{}, map[string]ProbeKill{}
	for _, o := range obs {
		key := o.Resource.String()
		if m := killedRE.FindStringSubmatch(str(o.Payload, "message")); probeKill(o) && m != nil && !o.Timestamp.Before(at[key]) {
			at[key], out[key] = o.Timestamp, ProbeKill{Container: m[1], Probe: strings.ToLower(m[2])}
		}
	}
	for _, o := range obs {
		k, ok := out[o.Resource.String()]
		if !ok {
			continue
		}
		switch o.Kind {
		case "event.recorded":
			if !strings.HasPrefix(strings.ToLower(str(o.Payload, "message")), k.Probe+" probe ") {
				continue
			}
			k.Failures++
			if k.Message.ID == "" || !o.Timestamp.Before(k.Message.Timestamp) {
				k.Message = o
			}
		case "container.spec":
			for _, p := range PayloadMaps(o.Payload, "probes") {
				if n, _ := PayloadInt64(p, "timeout_seconds"); str(p, "type") == k.Probe && str(o.Payload, "container") == k.Container {
					k.Timeout = n
				}
			}
		}
		out[o.Resource.String()] = k
	}
	return out
}

func probeKill(o model.Observation) bool {
	return o.Kind == "event.recorded" && str(o.Payload, "reason") == "Killing" && probeKillRE.MatchString(str(o.Payload, "message"))
}

// ExitedAlone returns, per pod, the exit code of a process that ended by itself:
// not with success, not by a signal, and with no probe kill on record.
func ExitedAlone(obs []model.Observation) map[string]int64 {
	kills := ProbeKills(obs)
	out := map[string]int64{}
	for _, o := range obs {
		if o.Kind != "container.terminated" || str(o.Payload, "reason") == "OOMKilled" {
			continue
		}
		// 128 and above means that a signal ended the process, 143 is the
		// SIGTERM of a normal stop.
		code, ok := PayloadInt64(o.Payload, "exit_code")
		if key := o.Resource.String(); ok && code > 0 && code < 128 && kills[key] == 0 {
			out[key] = code
		}
	}
	return out
}

var (
	probeCommandRE = regexp.MustCompile(`(?i)probe failed: command timed out: "(.*)" timed out`)
	probeAddressRE = regexp.MustCompile(`https?://(?:[^\s"'/@]*@)?(\[[^\]]*\]|[^\s"'/:]+)|(<url>)`)
	loopbackRE     = regexp.MustCompile(`^(?i:localhost|127\.[0-9.]+|0\.0\.0\.0|\[::1?\])$`)
)

// ProbeCall is a probe that asks another address, and that address stays silent.
type ProbeCall struct {
	Host   string // empty when the recording was redacted
	Events int64
	Last   model.Observation
}

// UnansweredProbeCalls finds pods whose probe runs a command against another
// address and times out. The pod then waits for something else. Pods with a
// recorded dependency or too little CPU are left out, because the reason is
// known there.
func UnansweredProbeCalls(obs []model.Observation) map[string]ProbeCall {
	known := map[string]bool{}
	for _, o := range obs {
		if o.Kind == "dependency.state" {
			known[o.Resource.String()] = true
		}
	}
	for k := range CPUStarved(obs) {
		known[k] = true
	}
	out := map[string]ProbeCall{}
	for _, o := range obs {
		key := o.Resource.String()
		if o.Kind != "event.recorded" || known[key] || str(o.Payload, "reason") != "Unhealthy" {
			continue
		}
		cmd := probeCommandRE.FindStringSubmatch(str(o.Payload, "message"))
		if cmd == nil {
			continue
		}
		m := probeAddressRE.FindStringSubmatch(cmd[1])
		if m == nil || loopbackRE.MatchString(m[1]) {
			continue
		}
		n, _ := PayloadInt64(o.Payload, "count")
		c := out[key]
		c.Host, c.Last = m[1], o
		c.Events += max(n, 1)
		out[key] = c
	}
	return out
}

// OOMKilled returns the resources with an OOM kill.
func OOMKilled(obs []model.Observation) map[string]bool {
	out := map[string]bool{}
	for _, o := range obs {
		if (o.Kind == "container.terminated" && str(o.Payload, "reason") == "OOMKilled") ||
			(o.Kind == "container.waiting" && str(o.Payload, "last_reason") == "OOMKilled") {
			out[o.Resource.String()] = true
		}
	}
	return out
}

// Dependency is a Service a pod calls, as found by the Kubernetes collector.
type Dependency struct {
	Pod       model.ResourceRef
	Service   string
	Namespace string
	// ViaKind says where the reference was found: probe, init, env, config or args.
	ViaKind string
	Via     string
	Exists  bool
	Ready   int64
	Total   int64
	// FailingPod is a broken pod behind the service.
	FailingPod    string
	FailingReason string
	// RootService is set when the pods behind Service are themselves waiting
	// for another service that is down.
	RootService   string
	RootNamespace string
	RootMissing   bool // it does not exist
	// ScaledToZero is the workload behind the service, when it has no replicas.
	ScaledToZero string
	// OnPurpose says which controller did that, or "".
	OnPurpose string
	// Idle is set when it did so because there is no work.
	Idle bool
	// Pull is why the image of the failing pod cannot be pulled, and RootReason
	// and RootPull say what is wrong with the pod behind RootService.
	Pull       *Pull
	RootPod    string
	RootReason string
	RootPull   *Pull
	// FailingMessage and RootMessage are what the runtime says about a container
	// that it cannot start.
	FailingMessage string
	RootMessage    string
	// Setting holds the name of a service that does not exist, in ConfigMap when that is
	// set. Similar are the services with almost that name.
	Setting, ConfigMap string
	Similar            []string
	Observation        model.Observation
}

// OnPurpose says which controller scaled a workload to 0 and when that ends, or
// "" when no controller left its mark.
func OnPurpose(o model.Observation) string {
	by := str(o.Payload, "scaled_down_by")
	if by == "" {
		return ""
	}
	if Idle(o) {
		return by + " did that, because none of its triggers is active. " + str(o.Payload, "scaled_down_until")
	}
	return strings.TrimSuffix(by+" did that on purpose. "+str(o.Payload, "scaled_down_until"), ". ")
}

// Idle reports a workload at 0 because there is no work for it. That is normal.
func Idle(o model.Observation) bool { return o.Payload["scaled_down_idle"] == true }

// ZeroKey is the evidence key for OnPurpose. internal/recommend reads it.
func ZeroKey(idle bool) string {
	if idle {
		return "idle"
	}
	return "onpurpose"
}

// HostDNS is a pod on the network of its node that asks the DNS of the node for a Service.
type HostDNS struct {
	Service, Namespace string
	Fact               string
}

// HostDNSes returns them per pod.
func HostDNSes(obs []model.Observation) map[string]HostDNS {
	out := map[string]HostDNS{}
	for _, o := range obs {
		if o.Kind == "network.hostdns" {
			out[o.Resource.String()] = HostDNS{Service: str(o.Payload, "service"), Namespace: str(o.Payload, "in_namespace"), Fact: o.ID}
		}
	}
	return out
}

// BlockedDependencies returns, per pod, the services it calls that a
// NetworkPolicy keeps it from.
func BlockedDependencies(obs []model.Observation) map[string][]Blocked {
	out := map[string][]Blocked{}
	for _, o := range obs {
		if o.Kind != "dependency.state" {
			continue
		}
		if names := PayloadStrings(o.Payload, "blocked_by"); len(names) > 0 {
			key := o.Resource.String()
			out[key] = append(out[key], Blocked{Service: str(o.Payload, "service"), ViaKind: str(o.Payload, "via_kind"),
				Via: str(o.Payload, "via"), Policies: names, Direction: str(o.Payload, "blocked_direction")})
		}
	}
	return out
}

// LookupRE matches a log line about a name that could not be resolved.
var LookupRE = regexp.MustCompile(`(?i)bad address|no such host|name resolution|name or service not known|could not resolve|getaddrinfo|lookup .* (timeout|timed out|i/o)|resolv`)

// DNSBlocked returns the pods that a NetworkPolicy keeps from the cluster DNS and
// that log a failed lookup.
func DNSBlocked(obs []model.Observation) map[string]string {
	policy := map[string]string{}
	for _, o := range obs {
		if names := PayloadStrings(o.Payload, "blocked_by"); o.Kind == "network.dns" && len(names) > 0 {
			policy[o.Resource.String()] = names[0]
		}
	}
	out := map[string]string{}
	for _, o := range obs {
		p := policy[o.Resource.String()]
		if p == "" || o.Kind != "log.snippet" {
			continue
		}
		for _, l := range PayloadStrings(o.Payload, "lines") {
			if LookupRE.MatchString(l) {
				out[o.Resource.String()] = p
			}
		}
	}
	return out
}

// Blocked is a service that a NetworkPolicy keeps a pod from.
type Blocked struct {
	Service, ViaKind, Via, Direction string
	Policies                         []string
}

// DeadDependencies returns, per pod, the services it calls that have no ready
// endpoint.
func DeadDependencies(obs []model.Observation) map[string][]Dependency {
	out := map[string][]Dependency{}
	noDNS, dnsDown := DNSBlocked(obs), DNSState(obs).Down
	for _, o := range obs {
		if o.Kind != "dependency.state" {
			continue
		}
		// Without a DNS no name can be resolved, so the log says nothing about this one.
		if o.Payload["looked_up"] == true && (dnsDown || noDNS[o.Resource.String()] != "") {
			continue
		}
		ready, _ := PayloadInt64(o.Payload, "ready_endpoints")
		if ready > 0 {
			continue
		}
		total, _ := PayloadInt64(o.Payload, "total_endpoints")
		exists, _ := o.Payload["exists"].(bool)
		key := o.Resource.String()
		ns, rootNS := str(o.Payload, "in_namespace"), str(o.Payload, "root_namespace")
		if ns == "" {
			ns = o.Resource.Namespace
		}
		if rootNS == "" {
			rootNS = o.Resource.Namespace
		}
		out[key] = append(out[key], Dependency{
			Pod:           o.Resource,
			Service:       str(o.Payload, "service"),
			Namespace:     ns,
			RootNamespace: rootNS,
			RootMissing:   o.Payload["root_missing"] == true,
			Setting:       str(o.Payload, "setting"),
			ConfigMap:     str(o.Payload, "configmap"),
			Similar:       PayloadStrings(o.Payload, "similar_services"),
			ViaKind:       str(o.Payload, "via_kind"),
			Via:           str(o.Payload, "via"),
			Exists:        exists,
			Ready:         ready,
			Total:         total,
			FailingPod:    str(o.Payload, "failing_pod"),
			FailingReason: str(o.Payload, "failing_reason"),
			RootService:   str(o.Payload, "root_service"),
			ScaledToZero:  str(o.Payload, "scaled_to_zero"),
			OnPurpose:     OnPurpose(o),
			Idle:          Idle(o),
			Pull:          pullOf(o, "failing_", str(o.Payload, "failing_reason")),
			RootPod:       str(o.Payload, "root_failing_pod"),
			RootReason:    str(o.Payload, "root_failing_reason"),
			RootPull:      pullOf(o, "root_failing_", str(o.Payload, "root_failing_reason")),
			Observation:   o,

			FailingMessage: str(o.Payload, "failing_message"),
			RootMessage:    str(o.Payload, "root_failing_message"),
		})
	}
	return out
}

const (
	// throttledRatio is the share of CPU periods with throttling above which
	// a container is starved.
	throttledRatio = 0.25
	// tinyCPUMillis is a CPU limit low enough to suspect starvation without a
	// metric to prove it.
	tinyCPUMillis = 50
)

// Starvation is a container that does not get enough CPU to answer in time.
type Starvation struct {
	Container string
	Limit     string
	// Ratio is the measured share of throttled periods, or -1 when no metric
	// was collected.
	Ratio float64
	// Timeouts is how many probe timeout events point the same way.
	Timeouts int
	Last     model.Observation
}

// CPUStarved finds pods whose probes time out while a CPU limit holds the
// container back. A measured throttling ratio decides when there is one. If
// there is none, only a very small limit counts.
func CPUStarved(obs []model.Observation) map[string]Starvation {
	type podFacts struct {
		timeouts  int
		last      model.Observation
		limits    map[string]string
		order     []string
		throttled map[string]float64
		periods   map[string]float64
	}
	pods := map[string]*podFacts{}
	get := func(k string) *podFacts {
		if pods[k] == nil {
			pods[k] = &podFacts{limits: map[string]string{}, throttled: map[string]float64{}, periods: map[string]float64{}}
		}
		return pods[k]
	}
	for _, o := range obs {
		key := o.Resource.String()
		switch o.Kind {
		case "event.recorded":
			if str(o.Payload, "reason") == "Unhealthy" && TimedOut(str(o.Payload, "message")) {
				p := get(key)
				n, ok := PayloadInt64(o.Payload, "count")
				if !ok || n < 1 {
					n = 1
				}
				p.timeouts += int(n)
				p.last = o
			}
		case "container.spec":
			if l, ok := PayloadStringMap(o.Payload, "limits"); ok && l["cpu"] != "" && o.Payload["init"] != true {
				p, c := get(key), str(o.Payload, "container")
				if _, dup := p.limits[c]; !dup {
					p.order = append(p.order, c)
				}
				p.limits[c] = l["cpu"]
			}
		case "metric.series":
			first, ok1 := PayloadFloat(o.Payload, "first")
			last, ok2 := PayloadFloat(o.Payload, "last")
			if !ok1 || !ok2 || last < first {
				continue // a counter reset carries no usable delta
			}
			switch str(o.Payload, "metric") {
			case "container_cpu_cfs_throttled_periods_total":
				get(key).throttled[str(o.Payload, "container")] = last - first
			case "container_cpu_cfs_periods_total":
				get(key).periods[str(o.Payload, "container")] = last - first
			}
		}
	}
	out := map[string]Starvation{}
	for key, p := range pods {
		if p.timeouts == 0 {
			continue
		}
		for _, c := range p.order {
			s := Starvation{Container: c, Limit: p.limits[c], Ratio: -1, Timeouts: p.timeouts, Last: p.last}
			if t, ok := p.throttled[c]; ok && p.periods[c] > 0 {
				s.Ratio = t / p.periods[c]
				if s.Ratio < throttledRatio {
					continue // measured, and not starved
				}
			} else {
				q, err := resource.ParseQuantity(s.Limit)
				if err != nil || q.MilliValue() > tinyCPUMillis {
					continue
				}
			}
			out[key] = s
			break
		}
	}
	return out
}

// TimedOut reports a message about an answer that did not come in time.
func TimedOut(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "timed out") || strings.Contains(m, "timeout") || strings.Contains(m, "deadline exceeded")
}

// OwnerChain walks from a pod up to its workload and returns the highest first.
func OwnerChain(obs []model.Observation, at model.ResourceRef) []model.ResourceRef {
	var out []model.ResourceRef
	for range 3 {
		i := slices.IndexFunc(obs, func(o model.Observation) bool {
			return o.Kind == "resource.owner" && o.Resource.Name == at.Name && o.Resource.Namespace == at.Namespace && strings.EqualFold(o.Resource.Kind, at.Kind)
		})
		if i < 0 {
			break
		}
		at = model.ResourceRef{Kind: strings.ToLower(str(obs[i].Payload, "owner_kind")), Namespace: at.Namespace, Name: str(obs[i].Payload, "owner_name")}
		out = append([]model.ResourceRef{at}, out...)
	}
	return out
}

// PullProblem sorts the message of a failed image pull: "never", "signature",
// "registry", "name", "refused", "missing", or "" when it gives no reason.
func PullProblem(msg string) string {
	switch {
	case strings.Contains(msg, "ErrImageNeverPull"):
		return "never"
	case strings.Contains(msg, "SignatureValidationFailed"):
		return "signature"
	case registryRE.MatchString(msg): // first: "lookup x: no such host" also says that something was not found
		return "registry"
	case strings.Contains(msg, "InvalidImageName"):
		return "name"
	case pullAuthRE.MatchString(msg):
		return "refused"
	case noImageRE.MatchString(msg):
		return "missing"
	}
	return ""
}

var (
	registryRE = regexp.MustCompile(`(?i)no such host|i/o timeout|deadline exceeded|connection (?:refused|reset)|tls handshake|x509|\b50\d |service unavailable|too ?many ?requests|rate limit|unreachable|no route to host|server misbehaving|unexpected EOF|no space left|RegistryUnavailable`)
	pullAuthRE = regexp.MustCompile(`(?i)unauthorized|authentication required|denied|forbidden|no basic auth|may require`)
	noImageRE  = regexp.MustCompile(`(?i)not ?found|manifest unknown|does not exist|no matching manifest|no match for platform|invalid reference format|couldn't parse image`)
)

// Pull is a failed image pull.
type Pull struct {
	Problem string // see PullProblem
	// Secrets are the pull secrets of the pod. Known is false in a record from
	// before v1.7.0, which does not have them.
	Secrets []string
	Known   bool
}

func pullOf(o model.Observation, prefix, reason string) *Pull {
	if !strings.Contains(reason, "Image") && reason != "SignatureValidationFailed" && reason != "RegistryUnavailable" {
		return nil
	}
	_, known := o.Payload[prefix+"pull_secrets"]
	return &Pull{PullProblem(reason + " " + str(o.Payload, prefix+"message")), PayloadStrings(o.Payload, prefix+"pull_secrets"), known}
}

// PullSecrets returns the pull secrets of a pod, and whether they were recorded.
func PullSecrets(obs []model.Observation, pod model.ResourceRef) ([]string, bool) {
	for _, o := range obs {
		if _, known := o.Payload["pull_secrets"]; known && o.Kind == "pod.state" && o.Resource == pod {
			return PayloadStrings(o.Payload, "pull_secrets"), true
		}
	}
	return nil, false
}

// TooEarly names a pod that is not ready and had no time to get there, or is empty. It
// is also empty when another pod had that time, or when one crashed already.
func TooEarly(obs []model.Observation) string {
	down := map[string]bool{}
	for _, o := range obs {
		switch o.Kind {
		case "pod.state":
			down[o.Resource.String()] = down[o.Resource.String()] || str(o.Payload, "phase") == "Pending"
		case "container.running", "container.waiting":
			if o.Payload["ready"] != true && o.Payload["init"] != true {
				down[o.Resource.String()] = true
			}
		case "container.terminated":
			if str(o.Payload, "reason") != "Completed" {
				return ""
			}
		}
	}
	first := ""
	for _, o := range obs {
		if o.Kind != "pod.state" || !down[o.Resource.String()] {
			continue
		}
		age, ok := PayloadInt64(o.Payload, "age_seconds")
		if !ok || age >= StartupGrace {
			return ""
		}
		if first == "" {
			first = fmt.Sprintf("%s began to start %s ago", o.Resource, Moments(time.Duration(age)*time.Second))
		}
	}
	return first
}

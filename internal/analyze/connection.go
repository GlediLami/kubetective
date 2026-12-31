package analyze

import (
	"net"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// Unreached is a call that a pod could not make, as its own log says it.
type Unreached struct {
	Pod    model.ResourceRef
	Target string // host:port, or only the host. Empty when the log does not name it
	Lookup bool   // the name could not be resolved
	Line   string
	Fact   string
}

var (
	unreachedRE = regexp.MustCompile(`(?i)connection (?:refused|reset|timed out|attempt failed)|connect(?:ion)?\b.{0,80}\b(?:failed|timed out|timeout)|(?:i/o|connect|connection) timeout|no route to host|(?:network|host) is unreachable|(?:could not|cannot|can't|couldn't|unable to|failed to|error) connect|\b(?:ECONNREFUSED|ECONNRESET|ETIMEDOUT|EHOSTUNREACH|ENETUNREACH)\b|max retries exceeded|timeout expired`)
	// workedRE is what a program logs when it got through after all.
	workedRE = regexp.MustCompile(`(?i)\b(?:connected|reconnected|established|recovered|succeeded|success(?:ful(?:ly)?)?|ready|listening|started)\b`)
	notYetRE = regexp.MustCompile(`(?i)\b(?:not|never|before|until|waiting)\b`)

	// The places where programs write what they called, the surest one first.
	quotedHostRE = regexp.MustCompile(`(?i)host(?:name)?[= ]["']([\w.-]+)["'](?:[^\n]*?\bport[= ]"?(\d+))?`)
	portWordRE   = regexp.MustCompile(`(?i)(?:to|at|host) ["']?([\w.-]*[\w-])["']?(?: \([^)]*\))?,? port (\d+)`)
	schemeRE     = regexp.MustCompile(`\b[a-z][a-z0-9+.-]*://(?:[^\s/@"']*@)?(\[[0-9a-f:]+\]|[\w.-]+)(?::(\d+))?`)
	hostPortRE   = regexp.MustCompile(`(\[[0-9a-fA-F:]+\]|[a-zA-Z0-9][\w.-]*):(\d{2,5})\b`)
	plainIPRE    = regexp.MustCompile(`\b(\d{1,3}(?:\.\d{1,3}){3})\b`)
	hiddenRE     = regexp.MustCompile(`<(?:ip|url)>`) // a record without addresses

	lookedUpRE = []*regexp.Regexp{
		regexp.MustCompile(`(?i)bad address ['"]?([\w.-]+)`),
		regexp.MustCompile(`(?i)lookup ([\w.-]+)`),
		regexp.MustCompile(`(?i)getaddrinfo (?:ENOTFOUND|EAI_AGAIN) ([\w.-]+)`),
		regexp.MustCompile(`(?i)could not (?:resolve|translate) host(?: name)?:? ['"]?([\w.-]+)`),
		regexp.MustCompile(`(?i)UnknownHostException: ([\w.-]+)`),
		regexp.MustCompile(`(?i)host not found in upstream ['"]?([\w.-]+)`),
		regexp.MustCompile(`(?i)failed to resolve ['"]?([\w.-]+)`),
		regexp.MustCompile(`(?i)nslookup: can't resolve ['"]?([\w.-]+)`),
		regexp.MustCompile(`(?i)server can't find ([\w.-]+): NXDOMAIN`),
	}
	awaitedRE    = regexp.MustCompile(`(?i)^\W*(?:\S+ )?waiting for (?:service )?['"]?([a-z0-9][a-z0-9.-]*[a-z0-9])(?::\d{2,5}\b|['"]? to resolve)`)
	unresolvedRE = regexp.MustCompile(`(?i)bad address|no such host|name resolution|name or service not known|nodename nor servname|could not (?:resolve|translate) host|getaddrinfo|\blookup \S+.* (?:timeout|timed out|i/o|refused|misbehaving)|server misbehaving|UnknownHostException|host not found in upstream|failed to resolve|unresolved address|nslookup: can't resolve|server can't find \S+: NXDOMAIN`)
)

// UnreachedCalls finds, for every pod that is broken, the last call that failed. A pod
// that got through later, or that failed over something else after it, has none.
func UnreachedCalls(obs []model.Observation) map[string]Unreached {
	broken := Failing(obs)
	out := map[string]Unreached{}
	for _, o := range obs {
		key := o.Resource.String()
		if _, done := out[key]; o.Kind != "log.snippet" || !broken[key] || done {
			continue
		}
		if line, lookup := lastUnreached(PayloadStrings(o.Payload, "lines")); line != "" {
			u := Unreached{Pod: o.Resource, Lookup: lookup, Line: line, Fact: o.ID, Target: targetOf(line, lookup)}
			if !u.Local() {
				out[key] = u
			}
		}
	}
	return out
}

// AwaitedHost is the name that a log cannot resolve, or that it says it waits for, or "".
func AwaitedHost(lines []string) string {
	if line, lookup := lastUnreached(lines); lookup {
		return targetOf(line, true)
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			if m := awaitedRE.FindStringSubmatch(l); m != nil {
				return m[1]
			}
			return ""
		}
	}
	return ""
}

// FailedLookup is the name that a log cannot resolve at its end, or "".
func FailedLookup(lines []string) string {
	if line, lookup := lastUnreached(lines); lookup {
		return targetOf(line, true)
	}
	return ""
}

// consequence reports a line that comes again and again, and each time directly after a
// failed call: "push failed, 0 samples delivered". An error of its own comes alone too, or
// it has its own reason: "config key interval is invalid", "migration failed: no column id".
func consequence(lines []string, line string) bool {
	if !onlyFailedRE.MatchString(line) || ownReasonRE.MatchString(line) {
		return false
	}
	line = digitsRE.ReplaceAllString(line, "0")
	n, before := 0, ""
	for _, l := range lines {
		l = strings.TrimSpace(escapedQuoteRE.ReplaceAllString(l, `"`))
		if l == "" {
			continue
		}
		if digitsRE.ReplaceAllString(l, "0") == line {
			if before != "" && !unresolvedRE.MatchString(before) && !unreachedRE.MatchString(before) {
				return false
			}
			n++
		}
		before = l
	}
	return n > 1
}

var (
	digitsRE     = regexp.MustCompile(`\d+`)
	onlyFailedRE = regexp.MustCompile(`(?i)\b(failed|failure|lost|dropped|skipped|gave up|giving up|not (sent|delivered|pushed|saved|stored))\b`)
	ownReasonRE  = regexp.MustCompile(`(?i)\b(fatal|panic|exception|traceback|invalid|missing|denied|forbidden|unauthori[sz]ed|unknown|expired|exist|not found|because|due to|exit(ing|ed)?)\b|\b(failed|failure)\b[^,]*:\s*\S`)
)

func lastUnreached(lines []string) (line string, lookup bool) {
	after := 0 // lines about something else that came later
	defer func() {
		// One failure at the start, and then normal work: it got through without saying so.
		if after >= workAfter && !repeated(lines) {
			line, lookup = "", false
		}
	}()
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(escapedQuoteRE.ReplaceAllString(lines[i], `"`))
		switch {
		case l == "" || SaysNoError(l):
			if workedRE.MatchString(l) && !notYetRE.MatchString(l) {
				return "", false
			}
		case spaceGone(l):
			return "", false // the disk is the reason then, whatever else the line names
		case unresolvedRE.MatchString(l):
			return l, true
		case unreachedRE.MatchString(l):
			return l, false
		case workedRE.MatchString(l) && !notYetRE.MatchString(l) && !errorRE.MatchString(l):
			return "", false
		case errorRE.MatchString(l) && !followsRE.MatchString(l) && !consequence(lines, l):
			return "", false // what it says last is something else
		case !errorRE.MatchString(l):
			after++
		}
	}
	return "", false
}

func spaceGone(line string) bool { _, ok := DiskLine(line); return ok }

// workAfter is how many other lines make a single failure a thing of the past.
const workAfter = 3

func repeated(lines []string) bool {
	n := 0
	for _, l := range lines {
		if unresolvedRE.MatchString(l) || unreachedRE.MatchString(l) {
			n++
		}
	}
	return n > 1
}

// followsRE matches an error that only tells what the failed call led to, such as
// "loading terms failed" or a stack trace.
var followsRE = regexp.MustCompile(`(?i)load|fetch|sync|start|init|exit|retry|giving up|not ready|unavailable|shut|^\s+at |traceback|caused by|health`)

func targetOf(line string, lookup bool) string {
	if lookup {
		for _, re := range lookedUpRE {
			if m := re.FindStringSubmatch(line); m != nil {
				return strings.Trim(m[1], ".")
			}
		}
	}
	for _, re := range []*regexp.Regexp{quotedHostRE, portWordRE, schemeRE, hostPortRE} {
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			if !isHost(m[1]) {
				continue
			}
			if m[2] != "" {
				return m[1] + ":" + m[2]
			}
			return m[1]
		}
	}
	if m := plainIPRE.FindString(line); m != "" {
		return m
	}
	return hiddenRE.FindString(line)
}

// isHost leaves out what only looks like one: a clock time or a source file.
func isHost(s string) bool {
	if clockRE.MatchString(s) {
		return false
	}
	return strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ[") && !sourceRE.MatchString(s) || net.ParseIP(s) != nil
}

// clockRE matches the start of a timestamp such as 2026-12-30T10:15:02Z.
var clockRE = regexp.MustCompile(`^\d{4}-?\d\d-?\d\dT\d\d$`)

var sourceRE = regexp.MustCompile(`(?i)\.(?:go|py|js|ts|java|rb|rs|php|c|cc|cpp|cs|kt|scala|ex)$`)

// Host is the target without its port.
func (u Unreached) Host() string {
	if h, _, err := net.SplitHostPort(u.Target); err == nil {
		return h
	}
	return strings.Trim(u.Target, "[]")
}

// Local reports a call of the pod to itself.
func (u Unreached) Local() bool {
	ip := net.ParseIP(u.Host())
	return strings.EqualFold(u.Host(), "localhost") || ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// Service is the name and the namespace of a target that is a Service in the cluster by
// its name, or empty.
func (u Unreached) Service() (name, ns string) {
	p := strings.Split(u.Host(), ".")
	if len(p) >= 3 && p[2] == "svc" {
		return p[0], p[1]
	}
	return "", ""
}

// LookupFailed reports a log line about a name that could not be resolved.
func LookupFailed(line string) bool { return unresolvedRE.MatchString(line) && !SaysNoError(line) }

// Outside reports a target that is surely not in the cluster: a public address, or a
// name of a public domain.
func (u Unreached) Outside() bool {
	if ip := net.ParseIP(u.Host()); ip != nil {
		return ip.IsGlobalUnicast() && !ip.IsPrivate()
	}
	h := strings.TrimSuffix(u.Host(), ".")
	return strings.Contains(h, ".") && !strings.HasSuffix(h, ".local") && !strings.HasSuffix(h, ".svc") && !strings.HasSuffix(h, ".internal") && publicRE.MatchString(h)
}

// publicRE wants a known ending, because "db.shop" can be a Service in another namespace.
var publicRE = regexp.MustCompile(`(?i)\.(?:com|net|org|io|dev|de|eu|cloud|app|ai|co|uk|fr|info|biz|gov|edu|example)$`)

// ClusterDNS is what is known about the pods that answer name lookups.
type ClusterDNS struct {
	Known, Down       bool
	Total             int64
	Workload          string // deployment/coredns
	Namespace         string
	Pod, Reason, Line string
	Zero              bool
	Fact              string
}

// DNSState reads it. The Deployment counts only when no pod was looked at.
func DNSState(obs []model.Observation) ClusterDNS {
	var d ClusterDNS
	for _, o := range obs {
		switch {
		case o.Kind == "dns.state":
			ready, _ := PayloadInt64(o.Payload, "ready")
			d = ClusterDNS{Known: true, Down: ready == 0, Namespace: o.Resource.Namespace, Pod: str(o.Payload, "failing_pod"), Reason: str(o.Payload, "failing_reason"), Line: str(o.Payload, "failing_log"), Fact: o.ID}
			d.Total, _ = PayloadInt64(o.Payload, "total")
			if w := str(o.Payload, "workload"); w != "" {
				d.Workload = str(o.Payload, "workload_kind") + "/" + w
			}
			return d
		case o.Kind == "deployment.state" && o.Resource.Namespace == "kube-system" && strings.Contains(o.Resource.Name, "dns"):
			have, known := PayloadInt64(o.Payload, "available_replicas")
			want, _ := PayloadInt64(o.Payload, "desired_replicas")
			if known && !(d.Known && !d.Down) {
				d = ClusterDNS{Known: true, Down: have == 0, Total: want, Zero: want == 0, Namespace: o.Resource.Namespace, Workload: "deployment/" + o.Resource.Name, Fact: o.ID}
			}
		}
	}
	return d
}

// Text says what is wrong with the DNS, for a claim. withLog adds its last log line.
func (d ClusterDNS) Text(withLog bool) string {
	what := "the cluster DNS has no ready pods"
	if d.Workload != "" {
		what = "the cluster DNS (" + d.Workload + " in " + d.Namespace + ") has no ready pods"
	}
	switch {
	case d.Zero:
		what += ", because it is scaled to 0"
	case d.Reason != "":
		what += ". Pod " + d.Pod + ": " + d.Reason
	}
	if withLog && d.Line != "" {
		what += `. Its log says: "` + d.Line + `"`
	}
	return what
}

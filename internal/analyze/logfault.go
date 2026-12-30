package analyze

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// What the last error in a log says about a login and about versions.
var (
	loginRefusedRE = regexp.MustCompile(`(?i)password authentication failed|access denied for user|WRONGPASS|invalid username(?:-password| or password)|(?:incorrect|wrong|invalid) password|login failed for user|authentication failed`)
	versionsRE     = regexp.MustCompile(`(?i)(?:client|server) version mismatch|server version: .*; \S+ version:|(?:client|server) version \S+ is (?:too (?:old|new)|not supported)|unsupported (?:client|server) version`)
	accountRE      = regexp.MustCompile(`(?i)user|passw|credential|login`)
	// A Secret can hold a certificate or the token for something else.
	loginWordRE = regexp.MustCompile(`(?i)pass|pwd|cred|auth|login|account|url|uri|dsn|database|(?:^|[^a-z])db(?:[^a-z]|$)`)
	notLoginRE  = regexp.MustCompile(`(?i)token|tls|cert|api_?key`)
	passwordRE  = regexp.MustCompile(`(?i)pass|pwd`)
	callerRE    = regexp.MustCompile(`(?i)\bfrom (?:client|peer|user|\S*\d)|\b(?:peer|remote|caller)\b`) // the client is somebody else
	ofCronJobRE = regexp.MustCompile(`^(.+)-\d{8,}$`)
)

// SecretRef is a setting that takes its value from a Secret.
type SecretRef struct{ Setting, Path, Secret, Key string }

func (r SecretRef) String() string {
	what := r.Setting
	if what == "" {
		what = r.Path
	}
	from := "Secret " + r.Secret
	if r.Key != "" {
		from = "key " + r.Key + " of " + from
	}
	if what == "" {
		return from
	}
	return what + " from " + from
}

// Login is a password that the other side refused.
type Login struct {
	Line    string
	Own     SecretRef // empty when the spec does not say it
	Service string
	Other   string // the workload behind that Service
	Theirs  SecretRef
}

// RefusedLogin reads it from the log of a pod and the specs of both sides.
func RefusedLogin(obs []model.Observation, pod model.ResourceRef) (Login, bool) {
	var l Login
	var deps []model.Observation
	images, refs := map[string]string{}, map[string][]map[string]any{}
	for _, o := range obs {
		switch {
		case o.Resource != pod:
		case o.Kind == "container.spec":
			c := str(o.Payload, "container")
			images[c], refs[c] = str(o.Payload, "image"), PayloadMaps(o.Payload, "secret_refs")
		case o.Kind == "dependency.state":
			deps = append(deps, o)
		}
	}
	for _, o := range obs {
		if o.Kind != "log.snippet" || o.Resource != pod {
			continue
		}
		line, ok := errorLine(o) // CleanLine takes addresses out
		container := str(o.Payload, "container")
		if !ok || !refusesUs(line, images[container], deps) {
			continue
		}
		kind := kindOfLine(line)
		l.Line, l.Own = CleanLine(line), passwordOf(refs[container], kind)
		if d := serverOf(line, pod.Namespace, deps); d != nil {
			l.Service, l.Theirs = str(d.Payload, "service"), passwordOf(PayloadMaps(d.Payload, "backend_secrets"), kind)
			if w := str(d.Payload, "backend"); w != "" {
				l.Other = str(d.Payload, "backend_kind") + "/" + w
			}
		}
		return l, true
	}
	return l, false
}

// passwordOf picks the one setting that has to be the password for this kind of server,
// or none.
func passwordOf(refs []map[string]any, kind string) SecretRef {
	var all, named []SecretRef
	for _, r := range refs {
		s := SecretRef{str(r, "setting"), str(r, "path"), str(r, "object_name"), str(r, "key")}
		words := s.Setting + " " + s.Path + " " + s.Secret + " " + s.Key
		if k := kindNamed(words); k != "" && kind != "" && k != kind {
			continue // the password for another server
		}
		if s.Setting == "" && s.Path == "" || loginWordRE.MatchString(words) && !notLoginRE.MatchString(words) {
			all = append(all, s)
		}
		if passwordRE.MatchString(s.Setting) || s.Setting == "" && passwordRE.MatchString(s.Key) {
			named = append(named, s)
		}
	}
	for _, l := range [][]SecretRef{named, all} {
		if len(l) == 1 {
			return l[0]
		}
	}
	return SecretRef{}
}

// VersionClash is a log that says that two programs have versions that do not fit.
type VersionClash struct{ Container, Image, Line string }

// clashReach is how far from the last error a line about versions can stand.
const clashReach = 2

// ClashOf reads it from the last error of a pod and the lines next to it. A warning
// further up is not why it fails.
func ClashOf(obs []model.Observation, pod model.ResourceRef) (VersionClash, bool) {
	var c VersionClash
	for _, o := range obs {
		if o.Kind != "log.snippet" || o.Resource != pod {
			continue
		}
		lines := PayloadStrings(o.Payload, "lines")
		last, _ := errorLine(o)
		at := -1
		for i, l := range lines {
			if strings.TrimSpace(l) == last {
				at = i
			}
		}
		for i, l := range lines {
			if at >= 0 && i >= at-clashReach && i <= at+clashReach && versionsRE.MatchString(l) && !callerRE.MatchString(l) {
				c.Line, c.Container = CleanLine(l), str(o.Payload, "container") // the last one has the numbers
			}
		}
	}
	for _, o := range obs {
		if o.Kind == "container.spec" && o.Resource == pod && str(o.Payload, "container") == c.Container {
			c.Image = str(o.Payload, "image")
		}
	}
	return c, c.Line != "" && c.Image != ""
}

// CronJobOf is the CronJob of a Job, whose name ends in the scheduled minute.
func CronJobOf(job string) (string, bool) {
	m := ofCronJobRE.FindStringSubmatch(job)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// Killed is a process that SIGKILL ended, for a reason that Kubernetes does not know.
type Killed struct {
	Container, Node string
	// Why names what the node says about that moment, or is "".
	Why      string
	Says     string // the fact behind Why
	at       time.Time
	restarts int64
}

const (
	// killedWithin is how close an event of the node has to be to a SIGKILL.
	killedWithin = time.Minute
	// rebootSeen is how long after its containers ended a node reports its new boot.
	rebootSeen = 5 * time.Minute
)

// EndsProcesses reports an event of a node that explains a SIGKILL on it.
func EndsProcesses(o model.Observation) bool {
	r := str(o.Payload, "reason")
	return o.Kind == "event.recorded" && o.Resource.Kind == "node" && (r == "SystemOOM" || r == "Rebooted")
}

// byNode finds the event of its node that explains the last end of the container. A
// restart of the node explains one end, and not a container that ends again and again.
func (k Killed) byNode(obs []model.Observation) (why, says string) {
	for _, o := range obs {
		if !EndsProcesses(o) || o.Resource.Name != k.Node || k.at.IsZero() || o.Timestamp.IsZero() {
			continue
		}
		after := o.Timestamp.Sub(k.at)
		says = str(o.Payload, "reason") + ": " + Short(str(o.Payload, "message"), 160)
		switch {
		case str(o.Payload, "reason") == "SystemOOM" && after.Abs() <= killedWithin:
			return fmt.Sprintf("Node %s ran out of memory, and its kernel most likely killed container %s with SIGKILL (exit code 137)", k.Node, k.Container), says
		case str(o.Payload, "reason") == "Rebooted" && after >= -killedWithin && after <= rebootSeen && k.restarts <= 1:
			return fmt.Sprintf("Container %s most likely got SIGKILL (exit code 137) because node %s restarted", k.Container, k.Node), says
		}
	}
	return "", ""
}

// KilledFromOutside finds the pods where that is the only thing left: no OOMKilled, no
// memory limit that a child process could have hit, no failed probe, and no error in the
// log. Without the spec nobody knows, so then it is silent.
func KilledFromOutside(obs []model.Observation) map[string]Killed {
	kills, oom := ProbeKills(obs), OOMKilled(obs)
	out := map[string]Killed{}
	for _, o := range obs {
		code, _ := PayloadInt64(o.Payload, "exit_code")
		if o.Kind == "container.terminated" && code == 137 && str(o.Payload, "reason") != "OOMKilled" && kills[o.Resource.String()] == 0 && !oom[o.Resource.String()] {
			n, _ := PayloadInt64(o.Payload, "restarts")
			out[o.Resource.String()] = Killed{Container: str(o.Payload, "container"), at: o.Timestamp, restarts: n}
		}
	}
	specs, short := map[string]bool{}, map[string]time.Time{} // nodes without memory, and since when
	for _, o := range obs {
		key := o.Resource.String()
		k, ok := out[key]
		if o.Kind == "node.condition" && str(o.Payload, "type") == "MemoryPressure" && str(o.Payload, "status") == "True" {
			short[o.Resource.Name] = o.Timestamp
		}
		if !ok {
			continue
		}
		switch reason := str(o.Payload, "reason"); o.Kind {
		case "pod.state":
			k.Node = str(o.Payload, "node")
			out[key] = k
		case "container.terminated":
			if c, _ := PayloadInt64(o.Payload, "exit_code"); c != 137 && c != 0 {
				delete(out, key) // it also ends in another way
			}
		case "container.spec":
			limits, _ := PayloadStringMap(o.Payload, "limits")
			if str(o.Payload, "container") != k.Container {
				continue
			}
			if specs[key] = true; limits["memory"] != "" {
				delete(out, key)
			}
		case "log.snippet":
			if _, isErr := ErrorLine(o); isErr {
				delete(out, key)
			}
		case "event.recorded":
			msg := str(o.Payload, "message")
			if reason == "Unhealthy" && !strings.HasPrefix(msg, "Readiness") || reason == "OOMKilling" || reason == "Evicted" || reason == "Preempting" {
				delete(out, key)
			}
		}
	}
	for key, k := range out {
		if !specs[key] {
			delete(out, key)
			continue
		}
		k.Why, k.Says = k.byNode(obs)
		if since, ok := short[k.Node]; ok && k.Why == "" && !k.at.IsZero() && since.Sub(k.at) <= killedWithin {
			k.Why = fmt.Sprintf("Node %s is short of memory (MemoryPressure), and container %s most likely got SIGKILL (exit code 137) because of that", k.Node, k.Container)
			k.Says = "node condition: MemoryPressure=True"
		}
		out[key] = k
	}
	return out
}

// Claim says what is known and what is not.
func (k Killed) Claim() string {
	if k.Why != "" {
		return k.Why + ". It has no memory limit, it was not OOMKilled, and no liveness or startup probe failed"
	}
	return fmt.Sprintf("Something outside of the container most likely kills container %s with SIGKILL (exit code 137). It has no memory limit, it was not OOMKilled, and no liveness or startup probe failed. The API does not show what sends the signal", k.Container)
}

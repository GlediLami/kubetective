package analyze

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// ownerWorkload returns, per pod, the Deployment, StatefulSet or DaemonSet it
// belongs to.
func ownerWorkload(obs []model.Observation) map[string]string {
	up := map[string]string{}
	for _, o := range obs {
		if o.Kind == "resource.owner" {
			r := model.ResourceRef{Kind: strings.ToLower(str(o.Payload, "owner_kind")), Namespace: o.Resource.Namespace, Name: str(o.Payload, "owner_name")}
			up[strings.ToLower(o.Resource.Kind)+"/"+o.Resource.Namespace+"/"+o.Resource.Name] = r.Kind + "/" + r.Namespace + "/" + r.Name
		}
	}
	out := map[string]string{}
	for k := range up {
		if !strings.HasPrefix(k, "pod/") {
			continue
		}
		w := up[k]
		if above := up[w]; above != "" {
			w = above
		}
		out[k] = w
	}
	return out
}

// Rollout is the change that a failing pod came with.
type Rollout struct {
	Text string // what it changed
	// Waits is set when a StatefulSet updates its pods one by one and stops here.
	Waits       bool
	Observation model.Observation
}

// NewVersion returns, per pod, the last rollout of its workload, for pods that
// are of the new version: their revision is the new one, and they started after
// the rollout. When the version before failed too, the rollout is not named.
func NewVersion(obs []model.Observation) map[string]Rollout {
	owner := ownerWorkload(obs)
	last := map[string]model.Observation{}
	ordered := map[string]bool{}
	for _, o := range obs {
		key := strings.ToLower(o.Resource.Kind) + "/" + o.Resource.Namespace + "/" + o.Resource.Name
		if o.Kind == "rollout.changed" && !o.Timestamp.Before(last[key].Timestamp) {
			last[key] = o
		}
		if o.Kind == "workload.state" && o.Payload["ordered"] == true && o.Payload["rollout_pending"] == true && str(o.Payload, "strategy") != "OnDelete" {
			ordered[key] = true
		}
	}
	broken := map[string]bool{}
	failing := failingPods(obs)
	for w, r := range last {
		broken[w] = str(r.Payload, "previous_failing") != ""
	}
	for _, o := range obs {
		w := owner["pod/"+o.Resource.Namespace+"/"+o.Resource.Name]
		if o.Kind == "pod.state" && failing[o.Resource.String()] && otherVersion(o, last[w]) {
			broken[w] = true
		}
	}
	out := map[string]Rollout{}
	for _, o := range obs {
		if o.Kind != "pod.state" {
			continue
		}
		w := owner["pod/"+o.Resource.Namespace+"/"+o.Resource.Name]
		if r, ok := last[w]; ok && !broken[w] && !o.Timestamp.Before(r.Timestamp.Add(-time.Second)) {
			// A pod of the old version can be younger than the rollout too, for
			// example after an eviction.
			if otherVersion(o, r) {
				continue
			}
			out[o.Resource.String()] = Rollout{Text: ChangeText(r), Waits: ordered[w], Observation: r}
		}
	}
	return out
}

// inertRE matches the variables that only say which release it is.
var inertRE = regexp.MustCompile(`(?i)^(?:\w+_)?(?:RELEASE|VERSION|REVISION|REV|BUILD|COMMIT|SHA|TAG|DEPLOY\w*|RESTART\w*|ROLLOUT\w*|CHANGE_?CAUSE|TIMESTAMP)(?:_\w+)?$`)

var addressEnvRE = regexp.MustCompile(`(?i)host|addr|url|uri|endpoint|server|upstream|backend|dsn|broker|port|proxy`)

// Explains reports whether something that the rollout changed can be behind the
// failure. line is what the log or the probe says, and it is empty when nothing says
// why. Being the last change is no link.
func (r Rollout) Explains(line string, probe bool) bool {
	for _, c := range PayloadMaps(r.Observation.Payload, "changes") {
		if linked(c, line, probe) {
			return true
		}
	}
	return false
}

func linked(c map[string]any, line string, probe bool) bool {
	unreached := LookupRE.MatchString(line) || unreachedRE.MatchString(line)
	switch str(c, "field") {
	case "image", "command or arguments", "container added", "container removed":
		return true
	case "env":
		name := str(c, "env")
		switch {
		case strings.Contains(line, name):
			return true
		case inertRE.MatchString(name):
			return false
		}
		return line == "" || unreached && addressEnvRE.MatchString(name)
	case "env sources", "volumes", "volume mounts", "config key":
		return !unreached
	case "security context":
		return line == "" || readOnlyRE.MatchString(line) || deniedRE.MatchString(line)
	case "service account":
		return line == "" || rightsRE.MatchString(line)
	case "probes", "ports", "cpu limit", "cpu request":
		return probe
	case "memory limit":
		return line == ""
	}
	return false
}

var rightsRE = regexp.MustCompile(`(?i)forbidden|unauthorized|denied|credential|not authorized`)

// OtherVersionWorks reports a ready pod of the same workload that runs another
// version than this one. Then the new version is what makes the difference.
func OtherVersionWorks(obs []model.Observation, pod model.ResourceRef) bool {
	owner, hash, ready := ownerWorkload(obs), map[string]string{}, map[string]bool{}
	for _, o := range obs {
		switch key := o.Resource.String(); {
		case o.Kind == "pod.state":
			hash[key] = str(o.Payload, "revision_hash")
		case o.Kind == "container.running":
			if was, seen := ready[key]; !seen || was {
				ready[key] = o.Payload["ready"] == true
			}
		case o.Kind == "container.waiting" || o.Kind == "container.terminated" && o.Payload["previous"] != true:
			ready[key] = false
		}
	}
	this := pod.String()
	for key, h := range hash {
		if ready[key] && h != "" && hash[this] != "" && h != hash[this] && owner[this] != "" && owner[key] == owner[this] {
			return true
		}
	}
	return false
}

func otherVersion(pod, rollout model.Observation) bool {
	a, b := str(pod.Payload, "revision_hash"), str(rollout.Payload, "revision_hash")
	return a != "" && b != "" && a != b
}

// failingPods are the pods with a container that does not start or keeps crashing.
func failingPods(obs []model.Observation) map[string]bool {
	out, up := map[string]bool{}, map[string]bool{}
	for _, o := range obs {
		key := o.Resource.String()
		switch o.Kind {
		case "container.running":
			up[key] = up[key] || o.Payload["ready"] == true
		case "container.waiting":
			if r := str(o.Payload, "reason"); r != "ContainerCreating" && r != "PodInitializing" {
				out[key] = true
			}
		}
	}
	for _, o := range obs { // between two back-offs a container is not waiting
		code, _ := PayloadInt64(o.Payload, "exit_code")
		n, _ := PayloadInt64(o.Payload, "restarts")
		if key := o.Resource.String(); o.Kind == "container.terminated" && code != 0 && n >= 2 && !up[key] {
			out[key] = true
		}
	}
	return out
}

// Note says in a claim that the failure came with a rollout.
func (r Rollout) Note() string {
	s := fmt.Sprintf(". It came with the last rollout, which changed %s", Short(r.Text, 160))
	if r.Waits {
		s += ". The rollout waits at this pod"
	}
	return s
}

// OnlyProbes reports a rollout that changed nothing but probes, and which of them when
// that is known.
func (r Rollout) OnlyProbes() (probe string, ok bool) {
	c := PayloadMaps(r.Observation.Payload, "changes")
	if len(c) != 1 || str(c[0], "field") != "probes" {
		return "", false
	}
	probe, _, _ = strings.Cut(str(c[0], "to"), " ")
	return probe, true
}

// Custom is a custom resource that a pod waits for.
type Custom struct {
	Pod                       model.ResourceRef
	Kind, CR, Link, LinkKind  string
	Missing                   bool // Link is a Secret or ConfigMap that does not exist
	Creates                   bool // the resource is known to create Link
	Ready, Reason, Message    string
	Operator, OperatorProblem string
	Observation               model.Observation
}

// Name is how a reader would look for it.
func (c Custom) Name() string { return c.Kind + " " + c.CR }

// WaitsForCustom returns the custom resource behind each broken pod. The one
// that names a missing object only counts when the kubelet says it is missing.
func WaitsForCustom(obs []model.Observation) map[string]Custom {
	messages := map[string]string{}
	for _, o := range obs {
		if o.Kind == "event.recorded" || o.Kind == "container.waiting" {
			if m := str(o.Payload, "message"); strings.Contains(m, "not found") || strings.Contains(m, "couldn't find key") {
				messages[o.Resource.String()] += "\n" + m
			}
		}
	}
	out := map[string]Custom{}
	for _, o := range obs {
		key := o.Resource.String()
		if o.Kind != "customresource.state" {
			continue
		}
		c := Custom{Pod: o.Resource, Kind: str(o.Payload, "cr_kind"), CR: str(o.Payload, "cr_name"), Link: str(o.Payload, "link"), LinkKind: str(o.Payload, "link_kind"),
			Ready: str(o.Payload, "ready"), Reason: str(o.Payload, "reason"), Message: str(o.Payload, "message"),
			Operator: str(o.Payload, "operator"), OperatorProblem: str(o.Payload, "operator_problem"), Observation: o}
		c.Missing, c.Creates = c.LinkKind != "host", o.Payload["creates"] == true
		if c.Missing && !regexp.MustCompile(`(^|[^\w.-])`+regexp.QuoteMeta(c.Link)+`($|[^\w.-])`).MatchString(messages[key]) {
			continue
		}
		if _, ok := out[key]; !ok {
			out[key] = c
		}
	}
	return out
}

// WrongPorts returns, per pod, the service it calls on a port that service does
// not have. A probe or init container is the strongest place.
func WrongPorts(obs []model.Observation) map[string]WrongPort {
	out := map[string]WrongPort{}
	for _, o := range obs {
		port := str(o.Payload, "missing_port")
		if o.Kind != "dependency.state" || port == "" {
			continue
		}
		key := o.Resource.String()
		w := WrongPort{Service: str(o.Payload, "service"), Port: port, Ports: PayloadStrings(o.Payload, "service_ports"), ViaKind: str(o.Payload, "via_kind"), Via: str(o.Payload, "via")}
		if _, ok := out[key]; !ok || w.ViaKind == "probe" || w.ViaKind == "init" {
			out[key] = w
		}
	}
	return out
}

// WrongPort is a call to a port that a service does not have.
type WrongPort struct {
	Service, Port, ViaKind, Via string
	Ports                       []string
}

// SlowStart is a container that a probe kills while it is still starting.
type SlowStart struct {
	Probe  string // startup | liveness
	Budget int64  // seconds until the kill
	Line   string // the last thing the application said
	// Working is set when that line is about work that was not finished. Without
	// it, the application may as well never open the port.
	Working bool
	Answers bool // the port is open, and the application says 503
	Kills   int64
}

var (
	refusedRE = regexp.MustCompile(`(?i)(startup|liveness) probe failed:.*(connection refused|statuscode: 503)`)
	// workingRE matches a log that stops in the middle of a task. "starting" is no
	// such sign: it is often the only line of a program that then does its work.
	workingRE   = regexp.MustCompile(`(?i)\b(loading|migrating|applying migration|indexing|importing|downloading|restoring|replaying|recovering|rebuilding|compiling|warming up)\b`)
	probeKindRE = regexp.MustCompile(`(?i)failed (liveness|startup) probe`)
)

// SlowStarts finds the containers that were killed before they listened. The port
// refuses connections, and the log goes on without an error.
func SlowStarts(obs []model.Observation) map[string]SlowStart {
	kills, alone := ProbeKills(obs), ExitedAlone(obs)
	refused, killed, line, bad := map[string]bool{}, map[string]string{}, map[string]string{}, map[string]bool{}
	budget, answers := map[string]int64{}, map[string]bool{}
	for _, o := range obs {
		key := o.Resource.String()
		msg := str(o.Payload, "message")
		switch o.Kind {
		case "event.recorded":
			if m := refusedRE.FindStringSubmatch(msg); m != nil {
				of := key + strings.ToLower(m[1])
				refused[of] = true
				answers[of] = answers[of] || strings.Contains(strings.ToLower(msg), "statuscode")
			}
			if m := probeKindRE.FindStringSubmatch(msg); probeKill(o) && m != nil {
				killed[key] = strings.ToLower(m[1])
			}
		case "container.spec":
			for _, p := range PayloadMaps(o.Payload, "probes") {
				n, _ := PayloadInt64(p, "budget_seconds")
				budget[key+str(p, "type")] = n
			}
		case "log.snippet":
			if _, isErr := ErrorLine(o); isErr {
				bad[key] = true
			}
			line[key] = LastLine(o)
		}
	}
	out := map[string]SlowStart{}
	for key, probe := range killed {
		b := budget[key+probe]
		if _, exited := alone[key]; !refused[key+probe] || bad[key] || exited || b == 0 || line[key] == "" {
			continue
		}
		out[key] = SlowStart{Probe: probe, Budget: b, Line: line[key], Kills: kills[key], Working: workingRE.MatchString(line[key]), Answers: answers[key+probe]}
	}
	return out
}

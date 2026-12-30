package analyze

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// What the last error in a log says about a login and about versions.
var (
	loginRefusedRE = regexp.MustCompile(`(?i)password authentication failed|access denied for user|WRONGPASS|invalid username(?:-password| or password)|(?:incorrect|wrong|invalid) password|login failed for user|authentication failed`)
	versionsRE     = regexp.MustCompile(`(?i)version mismatch|server version: .*; \S+ version:|(?:client|server) version \S+ is (?:too (?:old|new)|not supported)|unsupported (?:client|server) version|client .* is too (?:old|new)`)
	passwordRE     = regexp.MustCompile(`(?i)pass|pwd`)
	ofCronJobRE    = regexp.MustCompile(`^(.+)-\d{8,}$`)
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
	container := ""
	for _, o := range obs {
		if o.Kind != "log.snippet" || o.Resource != pod {
			continue
		}
		if line, ok := ErrorLine(o); ok && loginRefusedRE.MatchString(line) {
			l.Line, container = line, str(o.Payload, "container")
			break
		}
	}
	if l.Line == "" {
		return l, false
	}
	services := 0
	for _, o := range obs {
		if o.Resource != pod {
			continue
		}
		switch o.Kind {
		case "container.spec":
			if str(o.Payload, "container") == container {
				l.Own = passwordOf(PayloadMaps(o.Payload, "secret_refs"))
			}
		case "dependency.state":
			// The line can name the service. Otherwise the only one with a password is it.
			name, ref := str(o.Payload, "service"), passwordOf(PayloadMaps(o.Payload, "backend_secrets"))
			inLine := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(l.Line)
			if ref == (SecretRef{}) && !inLine {
				continue
			}
			if services++; services > 1 && !inLine {
				if !strings.Contains(l.Line, l.Service) {
					l.Service, l.Other, l.Theirs = "", "", SecretRef{}
				}
				continue
			}
			l.Service, l.Theirs, l.Other = name, ref, ""
			if w := str(o.Payload, "backend"); w != "" {
				l.Other = str(o.Payload, "backend_kind") + "/" + w
			}
		}
	}
	return l, true
}

// passwordOf picks the one setting that has to be the password, or none.
func passwordOf(refs []map[string]any) SecretRef {
	var all, named []SecretRef
	for _, r := range refs {
		s := SecretRef{str(r, "setting"), str(r, "path"), str(r, "object_name"), str(r, "key")}
		all = append(all, s)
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

// ClashOf reads it from the last lines of a pod.
func ClashOf(obs []model.Observation, pod model.ResourceRef) (VersionClash, bool) {
	var c VersionClash
	for _, o := range obs {
		if o.Kind != "log.snippet" || o.Resource != pod {
			continue
		}
		for _, l := range PayloadStrings(o.Payload, "lines") {
			if versionsRE.MatchString(l) {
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
type Killed struct{ Container, Node string }

// KilledFromOutside finds the pods where that is the only thing left: no OOMKilled, no
// memory limit that a child process could have hit, no failed probe, and no error in the
// log. Without the spec nobody knows, so then it is silent.
func KilledFromOutside(obs []model.Observation) map[string]Killed {
	kills, oom := ProbeKills(obs), OOMKilled(obs)
	out := map[string]Killed{}
	for _, o := range obs {
		code, _ := PayloadInt64(o.Payload, "exit_code")
		if o.Kind == "container.terminated" && code == 137 && str(o.Payload, "reason") != "OOMKilled" && kills[o.Resource.String()] == 0 && !oom[o.Resource.String()] {
			out[o.Resource.String()] = Killed{Container: str(o.Payload, "container")}
		}
	}
	specs := map[string]bool{}
	for _, o := range obs {
		key := o.Resource.String()
		k, ok := out[key]
		if o.Kind == "node.condition" && str(o.Payload, "type") == "MemoryPressure" && str(o.Payload, "status") == "True" {
			return nil // that says enough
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
	for key := range out {
		if !specs[key] {
			delete(out, key)
		}
	}
	return out
}

// Claim says what is known and what is not.
func (k Killed) Claim() string {
	return fmt.Sprintf("Something outside of the container most likely kills container %s with SIGKILL (exit code 137). It has no memory limit, it was not OOMKilled, and no liveness or startup probe failed. The API does not show what sends the signal", k.Container)
}

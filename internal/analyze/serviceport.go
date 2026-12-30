package analyze

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// PortDoubt is a Service with ready addresses where facts say that nobody listens on the
// port it sends traffic to.
type PortDoubt struct {
	Service  model.ResourceRef
	Ports    []string // where the Service sends its traffic
	Declared []string // what the containers declare in place of it
	Probed   []string // what a probe asks and what answers
	Refused  []string // callers whose log says that the connection was refused
}

var (
	refusedCallRE = regexp.MustCompile(`(?i)connection refused|ECONNREFUSED`)
	listensRE     = regexp.MustCompile(`(?i)\b(?:listen(?:ing)?|serving|started|running)\b.*?[:\s](\d{2,5})\b`)
)

// RefusedBy reports a log whose last failed call was refused by this Service. The caller
// is in the same namespace.
func RefusedBy(lines []string, service, ns, ip string) bool {
	line, _ := lastUnreached(lines)
	if line == "" || !refusedCallRE.MatchString(line) {
		return false
	}
	host := Unreached{Target: targetOf(line, false)}.Host()
	return IsService(host, service, ns, ns) || ip != "" && ip != "None" && (host == ip || strings.Contains(line, "("+ip+")"))
}

// ListensElsewhere finds these Services. A log line of a pod that names the port as open
// ends the doubt.
func ListensElsewhere(obs []model.Observation) []PortDoubt {
	open := map[string]bool{}
	for _, o := range obs {
		if o.Kind != "log.snippet" {
			continue
		}
		for _, l := range PayloadStrings(o.Payload, "lines") {
			if m := listensRE.FindStringSubmatch(l); m != nil {
				open[o.Resource.Namespace+"/"+m[1]] = true
			}
		}
	}
	var out []PortDoubt
	for _, o := range obs {
		ready, _ := PayloadInt64(o.Payload, "ready_endpoints")
		ports := PayloadStrings(o.Payload, "unproven_ports")
		if o.Kind != "service.state" || ready == 0 || len(ports) == 0 {
			continue
		}
		d := PortDoubt{Service: o.Resource, Ports: ports, Probed: PayloadStrings(o.Payload, "probed_ports"), Refused: PayloadStrings(o.Payload, "refused_callers")}
		if len(PayloadStrings(o.Payload, "undeclared_ports")) > 0 {
			d.Declared = PayloadStrings(o.Payload, "declared_ports")
		}
		says := false
		for _, p := range ports {
			says = says || open[o.Resource.Namespace+"/"+p]
		}
		if !says {
			out = append(out, d)
		}
	}
	return out
}

// Facts counts the independent signs.
func (d PortDoubt) Facts() (n int) {
	for _, l := range [][]string{d.Declared, d.Probed, d.Refused} {
		if len(l) > 0 {
			n++
		}
	}
	return n
}

// Other is the port where the application seems to listen.
func (d PortDoubt) Other() string {
	if len(d.Probed) == 1 {
		return d.Probed[0]
	}
	if len(d.Probed) == 0 && len(d.Declared) == 1 {
		return d.Declared[0]
	}
	return ""
}

func (d PortDoubt) port() string { return strings.Join(d.Ports, ", ") }

// DeclaredText, ProbedText and RefusedText say each sign in words.
func (d PortDoubt) DeclaredText() string {
	return fmt.Sprintf("no container declares port %s, they declare %s", d.port(), strings.Join(d.Declared, ", "))
}

func (d PortDoubt) ProbedText() string {
	return fmt.Sprintf("the probe asks port %s and passes, and no probe asks %s", strings.Join(d.Probed, ", "), d.port())
}

func (d PortDoubt) RefusedText() string {
	return fmt.Sprintf("the log of %s says that the connection to the Service is refused", strings.Join(d.Refused, ", "))
}

// Claim names both ports.
func (d PortDoubt) Claim() string {
	s := fmt.Sprintf("Service %s sends traffic to port %s, and nothing seems to listen there", d.Service.Name, d.port())
	if o := d.Other(); o != "" {
		s += ". The application seems to listen on port " + o
	}
	return s
}

// Hint is for one sign alone.
func (d PortDoubt) Hint() string {
	s := fmt.Sprintf("Service %s sends traffic to port %s", d.Service.Name, d.port())
	switch {
	case len(d.Declared) > 0:
		s += ", which no container declares. They declare " + strings.Join(d.Declared, ", ")
	case len(d.Refused) > 0:
		return s + ", and " + d.RefusedText() + ". Check that the application listens there"
	default:
		s += ". No container declares it, and the probe asks port " + strings.Join(d.Probed, ", ")
	}
	return s + ". That can still work, so check that the application listens there"
}

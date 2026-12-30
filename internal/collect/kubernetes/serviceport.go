package kubernetes

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// maxCallers bounds the logs that are read for one Service.
const maxCallers = 3

// sidePortRE matches a port that is there for others than the callers of a Service.
var sidePortRE = regexp.MustCompile(`(?i)metric|prom|health|probe|admin|manage|monitor|debug|pprof|live|ready`)

// portFacts adds what speaks for or against a listener on the ports that a Service sends
// traffic to: the ports that the containers declare, and those that a probe asks and that
// answer. Nothing connects to a port here.
func portFacts(svc *corev1.Service, pods []*corev1.Pod, payload map[string]any) {
	if svc.Spec.ClusterIP == corev1.ClusterIPNone {
		return // its callers go to the pods, and targetPort has no effect
	}
	declared, probed := map[int]bool{}, map[int]bool{}
	asked, resolved := map[int]bool{}, map[string]int{}
	for _, p := range pods {
		ready := podReady(p)
		for i := range p.Spec.Containers {
			ctr := &p.Spec.Containers[i]
			own := map[string]int{}
			side := map[int]bool{}
			for _, port := range ctr.Ports {
				n := int(port.ContainerPort)
				own[port.Name], resolved[port.Name] = n, n
				if side[n] = sidePortRE.MatchString(port.Name); !side[n] {
					declared[n] = true
				}
			}
			for _, n := range probePorts(ctr, own) {
				if ready {
					asked[n] = true
					if !side[n] {
						probed[n] = true
					}
				}
			}
		}
	}
	var targets []string
	for _, p := range svc.Spec.Ports {
		n := int(p.TargetPort.IntVal)
		switch {
		case p.TargetPort.Type == intstr.String:
			n = resolved[p.TargetPort.StrVal]
		case n == 0:
			n = int(p.Port)
		}
		if n != 0 && !asked[n] {
			targets = append(targets, strconv.Itoa(n))
		}
	}
	// One port that surely works is enough: the others can be optional.
	if len(targets) == 0 || len(targets) < len(svc.Spec.Ports) {
		return
	}
	payload["unproven_ports"] = targets
	if len(declared) > 0 {
		payload["declared_ports"] = ports(declared)
	}
	if len(probed) > 0 {
		payload["probed_ports"] = ports(probed)
	}
}

func ports(set map[int]bool) []string {
	var list []int
	for n := range set {
		list = append(list, n)
	}
	slices.Sort(list)
	var out []string
	for _, n := range list {
		out = append(out, strconv.Itoa(n))
	}
	return out
}

// probePorts are the ports that the probes of a container ask.
func probePorts(ctr *corev1.Container, named map[string]int) (out []int) {
	for _, p := range []*corev1.Probe{ctr.ReadinessProbe, ctr.LivenessProbe, ctr.StartupProbe} {
		if p == nil {
			continue
		}
		at := func(port intstr.IntOrString) {
			n := int(port.IntVal)
			if port.Type == intstr.String {
				n = named[port.StrVal]
			}
			if n != 0 {
				out = append(out, n)
			}
		}
		switch {
		case p.HTTPGet != nil:
			at(p.HTTPGet.Port)
		case p.TCPSocket != nil:
			at(p.TCPSocket.Port)
		case p.GRPC != nil:
			out = append(out, int(p.GRPC.Port))
		}
	}
	return out
}

// refusedCallers looks into the logs of the callers of a Service, when it has ready
// addresses and nothing shows that somebody listens on its port.
func (c *run) refusedCallers(ctx context.Context, obs []model.Observation, target model.ResourceRef) {
	for i := range obs {
		o := &obs[i]
		if o.Kind != "service.state" || len(analyze.PayloadStrings(o.Payload, "unproven_ports")) == 0 {
			continue
		}
		if ready, _ := o.Payload["ready_endpoints"].(int); ready == 0 || o.Resource.Name != target.Name && len(analyze.PayloadStrings(o.Payload, "undeclared_ports")) == 0 {
			continue
		}
		if names := c.whoIsRefused(ctx, o.Resource); len(names) > 0 {
			p := map[string]any{"refused_callers": names}
			for k, v := range o.Payload {
				p[k] = v
			}
			*o = collect.NewObservation(o.Kind, o.Source, o.Timestamp, o.Resource, p, 1.0)
		}
	}
}

func (c *run) whoIsRefused(ctx context.Context, svc model.ResourceRef) (out []string) {
	services, err := c.servicesInNamespace(ctx, svc.Namespace)
	if err != nil {
		return nil
	}
	ip := ""
	for i := range services {
		if services[i].Name == svc.Name {
			ip = services[i].Spec.ClusterIP
		}
	}
	pods, err := c.podsInNamespace(ctx, svc.Namespace)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for i := range pods {
		p := &pods[i]
		name := WorkloadName(p)
		if len(seen) == maxCallers {
			break
		}
		if seen[name] || len(p.Spec.Containers) == 0 || !slices.ContainsFunc(c.references(ctx, p, false), func(r reference) bool { return r.service == svc.Name && r.namespace == svc.Namespace }) {
			continue
		}
		seen[name] = true
		raw, err := c.readLog(ctx, p, p.Spec.Containers[0].Name, DefaultMaxLogLines, false)
		if err != nil {
			if refused(err) {
				c.unreadFor(err, "pods/log", svc.Namespace, lost("pods/log"), needTrouble)
			}
			continue
		}
		if analyze.RefusedBy(strings.Split(string(raw), "\n"), svc.Name, svc.Namespace, ip) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

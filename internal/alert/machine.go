package alert

import (
	"net"
	"regexp"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// Host is what an alert says about its machine. Which node that is, only the cluster
// knows.
type Host struct {
	// Instance is the address or the name that Prometheus read from, without a port.
	Instance string
	// Nodename is the name that the machine gives itself.
	Nodename string
	// Namespace and Pod are those of the exporter that runs on it.
	Namespace, Pod string
}

const (
	whichNode  = "it is about a node, and no label says which one"
	allKubelet = "it is about the kubelets of the whole cluster, and names no node"
)

var (
	// nodeAlertRE matches the alerts of kube-prometheus about a node or its kubelet.
	nodeAlertRE = regexp.MustCompile(`^Kube(?:Node[A-Z]|let[A-Z])`)
	// nodeExporterRE matches the scrape job. The label "job" stays with the metrics of
	// the exporter, while a pod of that name can also be the one that crashes.
	nodeExporterRE = regexp.MustCompile(`(?i)node[-_]?exporter`)
	// mixinRE has the alerts of node-mixin, for rules that lost the label "job". Names
	// such as NodeApiDown are left to the pod that they name.
	mixinRE = regexp.MustCompile(`^Node(?:Filesystem(?:Space|Files)FillingUp|FilesystemAlmostOutOf(?:Space|Files)|Network(?:Receive|Transmit)Errs|NetworkInterfaceFlapping|` +
		`HighNumberConntrackEntriesUsed|TextFileCollectorScrapeError|Clock(?:SkewDetected|NotSynchronising)|RAID(?:Degraded|DiskFailure)|FileDescriptorLimit|CPUHighUsage|` +
		`SystemSaturation|Memory(?:MajorPagesFaults|HighUtilization)|DiskIOSaturation|SystemdService(?:Failed|Crashlooping)|BondingDegraded)$`)
)

// machine is what the labels of an alert say about a node.
type machine struct {
	about bool // the alert is about a node, whether or not it is known which one
	node  string
	host  Host
	why   string
}

func (m machine) target() (model.ResourceRef, bool) {
	name := m.node
	for _, s := range []string{m.host.Instance, m.host.Nodename, m.host.Pod} {
		if name == "" {
			name = s
		}
	}
	if name == "" {
		return model.ResourceRef{}, false
	}
	return model.ResourceRef{Kind: "node", Name: name}, true
}

// machineOf finds an alert about a node. Many alerts about a pod have the label "node"
// too, so it counts only when nothing else can be meant. The labels namespace and pod
// of an alert about a node are those of the exporter that reported it.
func machineOf(labels map[string]any) machine {
	text := func(k string) string { s, _ := labels[k].(string); return s }
	names := func(k labelHint) bool { return text(k.key) != "" }
	// A workload that the labels name, and not only an exporter.
	workload := text("persistentvolumeclaim") != "" ||
		slices.ContainsFunc(labelKeys, func(k labelHint) bool { return k.key != "pod" && k.typ != "namespace" && names(k) })
	name, node := text("alertname"), text("exported_node") // then "node" is where the exporter runs
	if node == "" {
		node = text("node")
	}
	if !isName(node) {
		node = ""
	}
	h := Host{Instance: hostOf(text("instance")), Nodename: strings.ToLower(text("nodename"))}
	if !isName(h.Nodename) {
		h.Nodename = ""
	}
	if ns, pod := text("namespace"), text("pod"); isName(ns) && isName(pod) {
		h.Namespace, h.Pod = ns, pod
	}
	fromState := strings.Contains(text("job")+text("pod"), "kube-state-metrics")
	switch {
	case workload:
		return machine{}
	case mixinRE.MatchString(name), nodeExporterRE.MatchString(text("job")) && (node != "" || h != Host{}):
	case nodeAlertRE.MatchString(name):
		// The pod is no exporter of this machine, and the address can be another one.
		h = Host{Instance: h.Instance}
		if fromState {
			h = Host{}
		}
	case node != "" && (!slices.ContainsFunc(labelKeys, names) || fromState && text("condition")+text("effect") != ""):
	default:
		return machine{}
	}
	switch {
	case node != "":
		return machine{about: true, node: node}
	case h != Host{}:
		return machine{about: true, host: h}
	case name == "KubeletDown":
		return machine{about: true, why: allKubelet}
	}
	return machine{about: true, why: whichNode}
}

// hostOf cuts the port off. The machine itself says nothing about which one it is.
func hostOf(instance string) string {
	host := strings.ToLower(strings.TrimSpace(instance))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	if host == "localhost" || ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) || ip == nil && !isName(host) {
		return ""
	}
	return host
}

// isHost reports a node that is known by its address so far.
func isHost(ref model.ResourceRef) bool { return ref.Kind == "node" && net.ParseIP(ref.Name) != nil }

// fromLabels takes the target from the labels of a payload that has no list of alerts.
func (p *Payload) fromLabels(labels map[string]any) bool {
	ref, ok := targetFromLabels(labels)
	p.Target, p.Print = ref, identity(labels)
	if m := machineOf(labels); m.about && m.node == "" {
		name, _ := labels["alertname"].(string)
		p.Alerts = []Single{{Name: firstNonEmpty(p.AlertName, name), Target: ref, Host: m.host, Why: m.why, Series: []Series{{ID: p.Print, About: aboutOf(labels, true)}}}}
	}
	return ok
}

// lost says why an alert about a node has no target, or "".
func (p *Payload) lost() string {
	for _, a := range p.Alerts {
		if a.Why != "" {
			return a.Why
		}
	}
	return ""
}

// Unplaced are the alerts about a node that is not known.
func (p *Payload) Unplaced() (out []Single) {
	for _, a := range p.Alerts {
		if a.Why != "" {
			out = append(out, a)
		}
	}
	return out
}

// WithNodes returns the payload with the nodes that find knows for each host. find
// returns the name of the node, or why there is none. The alerts keep their order. The
// target is empty when no alert has one.
func (p *Payload) WithNodes(find func(Host) (node, why string)) *Payload {
	if !slices.ContainsFunc(p.Alerts, func(a Single) bool { return a.Host != Host{} }) {
		return p
	}
	out := *p
	out.Alerts = slices.Clone(p.Alerts)
	for i := range out.Alerts {
		a := &out.Alerts[i]
		if a.Host == (Host{}) {
			continue
		}
		node, why := find(a.Host)
		a.Host, a.Why, a.Target = Host{}, why, model.ResourceRef{}
		if node != "" {
			a.Target, a.Why = model.ResourceRef{Kind: "node", Name: node}, ""
		}
	}
	out.Target = model.ResourceRef{}
	out.pick()
	return &out
}

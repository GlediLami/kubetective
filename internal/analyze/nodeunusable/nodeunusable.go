// Package nodeunusable finds why a node that answers takes no pods, or lets them
// fail: a cordon, a taint, a missing device, no room, versions that do not fit,
// and volumes that do not get to it or away from it. A node that does not answer
// or is under pressure has its own analyzer.
package nodeunusable

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	// fullPercent of the CPU or memory asked for leaves no room for a normal pod.
	fullPercent = 98
	// maxVolumes bounds the volumes that get a cause of their own.
	maxVolumes = 3
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string          { return "nodeunusable" }
func (a *Analyzer) Name() string        { return "Node Not Usable" }
func (a *Analyzer) StatusLabel() string { return "NODENOTUSABLE" }

// Precedence: below a node that is down or under pressure, which explain more.
func (a *Analyzer) Precedence() int { return 7 }

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string { return f.Title + ": " + f.Description }

func (a *Analyzer) Supports(o model.Observation) bool { return o.Kind == "node.state" }

// Hints says for every node with a problem what no collector can read. Only the
// host knows more than the API server.
func (a *Analyzer) Hints(obs []model.Observation) []model.EvidenceGap {
	target := slices.IndexFunc(obs, a.Supports)
	if target < 0 {
		return nil
	}
	early := tooEarly(obs[target])
	found, _, _, _ := a.Analyze(context.Background(), &analyze.AnalysisInput{Observations: obs})
	if len(found) == 0 && !slices.ContainsFunc(obs, analyze.NodeDown) && !slices.ContainsFunc(obs, pressure) {
		return early
	}
	return append(early, model.EvidenceGap{Category: "host", Expected: "the log of the kubelet and the host",
		Description: "the log of the kubelet and the host of " + obs[target].Resource.String() + " are not in the API of Kubernetes. On the machine: journalctl -u kubelet"})
}

// tooEarly names what is not ready yet and is too young to be called a problem. An
// answer without it would read as if all was well.
func tooEarly(o model.Observation) (out []model.EvidenceGap) {
	names := analyze.PayloadStrings(o.Payload, "young_pods")
	if ready, back := analyze.PayloadInt64(o.Payload, "ready_seconds"); back && len(names) > 0 {
		out = append(out, model.EvidenceGap{Category: "too-early", Expected: fmt.Sprintf("%d pod(s) on a node that became ready a moment ago", len(names)),
			Description: fmt.Sprintf("too early to judge: the pods %s on the node are not ready. The node became ready %s ago, and its pods need some minutes after that. Ask again in 5 minutes", analyze.Short(strings.Join(names, ", "), 200), analyze.Moments(time.Duration(ready)*time.Second))})
	} else if len(names) > 0 {
		out = append(out, model.EvidenceGap{Category: "too-early", Expected: fmt.Sprintf("%d pod(s) that are too young to judge", len(names)),
			Description: fmt.Sprintf("too early to judge: the pods %s on the node are not ready. They were made less than %d seconds ago, or their probes give them more time to start. Ask again in a minute", analyze.Short(strings.Join(names, ", "), 200), analyze.StartupGrace)})
	}
	if names = analyze.PayloadStrings(o.Payload, "detaching"); len(names) > 0 {
		out = append(out, model.EvidenceGap{Category: "too-early", Expected: fmt.Sprintf("%d volume(s) that are still detaching", len(names)),
			Description: fmt.Sprintf("too early to judge: the volumes %s are still detaching from the node. Kubernetes itself waits 6 minutes", analyze.Short(strings.Join(names, ", "), 200))})
	}
	return out
}

func pressure(o model.Observation) bool {
	t, _ := o.Payload["type"].(string)
	return o.Kind == "node.condition" && o.Payload["status"] == "True" && strings.HasSuffix(t, "Pressure")
}

// found collects the causes of one run.
type found struct {
	findings   []model.Finding
	hypotheses []model.Hypothesis
	evidence   []model.Evidence
}

func (f *found) add(c *analyze.Case, o model.Observation, claim string, cat model.HypothesisCategory, sev model.Severity) {
	h := c.Hypothesis(claim, cat)
	f.hypotheses = append(f.hypotheses, h)
	f.evidence = append(f.evidence, c.Evidence()...)
	f.findings = append(f.findings, model.Finding{ID: h.ID, Analyzer: "nodeunusable", Severity: sev, Title: "Node not usable", Description: claim, Timestamp: o.Timestamp})
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	f := &found{}
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		on := func(kind string) (out []model.Observation) {
			for _, x := range in.Observations {
				if x.Kind == kind && x.Resource == o.Resource {
					out = append(out, x)
				}
			}
			return out
		}
		version(f, o)
		volumes(f, o, on("volume.attachment"))
		if slices.ContainsFunc(on("node.condition"), analyze.NodeDown) {
			continue // the rest follows from that, or does not matter until it is back
		}
		devices(f, o)
		outOfMemory(f, o, on("event.recorded"))
		pods(f, o, on("node.pods"))
		switch {
		case cordon(f, o, in.Observations):
		case removal(f, o):
		default:
			full(f, o, on("node.volumes"))
		}
	}
	return f.findings, f.hypotheses, f.evidence, nil
}

func text(p map[string]any, k string) string  { s, _ := p[k].(string); return s }
func number(p map[string]any, k string) int64 { n, _ := analyze.PayloadInt64(p, k); return n }

func cordon(f *found, o model.Observation, obs []model.Observation) bool {
	if o.Payload["cordoned"] != true {
		return false
	}
	// The budget that holds the drain up says more.
	if slices.ContainsFunc(obs, func(x model.Observation) bool {
		return (x.Kind == "pdb.blocking" || x.Kind == "pdb.overlap") && x.Payload["node"] == o.Resource.Name
	}) {
		return true
	}
	c := analyze.NewCase("nodecordon", o.Resource.Name)
	c.For("flag", "spec.unschedulable of the node is true", score.WeightDecisive)
	if n, ok := analyze.PayloadInt64(o.Payload, "pods"); ok {
		still := fmt.Sprintf("%d pods still run on it", n)
		if n == 1 {
			still = "1 pod still runs on it"
		}
		c.For("pods", still, score.WeightSupporting)
	}
	if by := text(o.Payload, "cordoned_by"); by != "" {
		c.For("by", fmt.Sprintf("the client %q set that %s ago", by, analyze.Span(number(o.Payload, "cordoned_seconds"))), score.WeightContextual)
	}
	f.add(c, o, fmt.Sprintf("Node %s is cordoned, so it takes no new pods", o.Resource.Name), model.CatNodeUnusable, model.SevWarning)
	return true
}

func removal(f *found, o model.Observation) bool {
	for _, t := range analyze.PayloadMaps(o.Payload, "taints") {
		known := analyze.TaintOf(text(t, "taint_key"))
		if known.Problem == "" {
			continue
		}
		c := analyze.NewCase("nodetaint", o.Resource.Name)
		c.For("taint", fmt.Sprintf("the node has the taint %s, which is set by %s", text(t, "node_taint"), known.By), score.WeightDecisive)
		c.For("effect", "pods without a toleration for it cannot go there", score.WeightSupporting)
		f.add(c, o, fmt.Sprintf("Node %s takes no new pods: %s", o.Resource.Name, known.Problem), model.CatNodeUnusable, model.SevWarning)
		return true
	}
	return false
}

func devices(f *found, o model.Observation) {
	for _, r := range analyze.PayloadMaps(o.Payload, "resources") {
		name := text(r, "name")
		if r["gone"] == true {
			gone(f, o, r)
			return
		}
		if r["less"] != true {
			continue
		}
		claim := fmt.Sprintf("Node %s offers only %s of its %s %s", o.Resource.Name, text(r, "allocatable"), text(r, "capacity"), name)
		if text(r, "allocatable") == "0" {
			claim = fmt.Sprintf("Node %s offers none of its %s %s", o.Resource.Name, text(r, "capacity"), name)
		}
		c := analyze.NewCase("nodedevice", o.Resource.Name)
		c.For("capacity", fmt.Sprintf("%s: capacity %s, allocatable %s", name, text(r, "capacity"), text(r, "allocatable")), score.WeightDecisive)
		c.For("plugin", "the kubelet counts a device as allocatable only while its plugin calls it healthy", score.WeightSupporting)
		if asked := text(r, "requested"); asked != "" && asked != "0" {
			c.For("asked", fmt.Sprintf("the pods on the node ask for %s %s", asked, name), score.WeightContextual)
		}
		f.add(c, o, claim, model.CatNodeUnusable, model.SevHigh)
		return
	}
}

// gone says that pods ask for a device that the node does not list. Why it does not
// is not in the API.
func gone(f *found, o model.Observation, r map[string]any) {
	name, fact := text(r, "name"), "the node does not list %s at all"
	if r["listed"] == true {
		fact = "the node lists %s with capacity 0"
	}
	c := analyze.NewCase("nodedevice", o.Resource.Name)
	c.For("gone", fmt.Sprintf(fact, name), score.WeightDecisive)
	c.For("asked", fmt.Sprintf("the pods on the node ask for %s %s", text(r, "requested"), name), score.WeightPrimary)
	f.add(c, o, fmt.Sprintf("Pods on node %s ask for %s %s, and the node lists none", o.Resource.Name, text(r, "requested"), name), model.CatNodeUnusable, model.SevHigh)
}

func outOfMemory(f *found, o model.Observation, events []model.Observation) {
	for _, e := range events {
		if e.Payload["reason"] != "SystemOOM" {
			continue
		}
		c := analyze.NewCase("nodeoom", o.Resource.Name)
		c.For("event", "SystemOOM: "+analyze.Short(text(e.Payload, "message"), 160), score.WeightDecisive)
		c.For("scope", "it was the memory of the node, not the limit of one container", score.WeightSupporting)
		f.add(c, e, fmt.Sprintf("Node %s ran out of memory, and the kernel ended a process", o.Resource.Name), model.CatNode, model.SevHigh)
		return
	}
}

// pods looks for workloads that fail on this node and run on others. One such
// workload can have a reason of its own. A DaemonSet is the exception: its pods are
// the same everywhere.
func pods(f *found, o model.Observation, list []model.Observation) {
	for _, x := range list {
		var names []string
		agent := ""
		for _, p := range analyze.PayloadMaps(x.Payload, "failing") {
			ok, bad := number(p, "ok_elsewhere"), number(p, "failing_elsewhere")
			if ok == 0 || bad > 0 || p["fails_by_itself"] == true {
				continue
			}
			name := fmt.Sprintf("%s/%s (%s)", text(p, "in_namespace"), text(p, "pod"), text(p, "reason"))
			names = append(names, name)
			if text(p, "kind") == "daemonset" && ok >= 2 && agent == "" {
				agent = fmt.Sprintf("Pod %s/%s of a DaemonSet fails on node %s, and on no other node", text(p, "in_namespace"), text(p, "pod"), o.Resource.Name)
			}
		}
		if len(names) < 2 && agent == "" {
			continue
		}
		c := analyze.NewCase("nodepods", o.Resource.Name)
		c.For("failing", "they fail here: "+analyze.Short(strings.Join(names, ", "), 200), score.WeightPrimary)
		c.For("elsewhere", "pods of the same version are ready on other nodes, and none of them fails there", score.WeightStrong)
		claim := fmt.Sprintf("Pods of %d workloads fail only on node %s", len(names), o.Resource.Name)
		if len(names) < 2 {
			claim = agent
		}
		f.add(c, o, claim, model.CatNodeUnusable, model.SevHigh)
	}
}

func full(f *found, o model.Observation, volumes []model.Observation) {
	pods, limit := number(o.Payload, "pods"), number(o.Payload, "max_pods")
	why, fact := "", ""
	from := o
	if limit > 0 && pods >= limit {
		why, fact = fmt.Sprintf("it runs %d pods, and %d is its maximum", pods, limit), fmt.Sprintf("pods: %d of %d", pods, limit)
	}
	for _, r := range analyze.PayloadMaps(o.Payload, "resources") {
		name := text(r, "name")
		if n := number(r, "percent"); why == "" && n >= fullPercent && (name == "cpu" || name == "memory") {
			label := map[string]string{"cpu": "CPU", "memory": "memory"}[name]
			why = fmt.Sprintf("its pods ask for %d%% of its %s", n, label)
			fact = fmt.Sprintf("requested %s: %s of %s", label, text(r, "requested"), text(r, "allocatable"))
		}
	}
	for _, v := range volumes {
		if n, most := number(v.Payload, "attached"), number(v.Payload, "limit"); why == "" && most > 0 && n >= most {
			why = fmt.Sprintf("it holds %d volumes of the driver %s, and %d is the maximum", n, text(v.Payload, "driver"), most)
			fact, from = fmt.Sprintf("volumes of %s: %d of %d", text(v.Payload, "driver"), n, most), v
		}
	}
	if why == "" {
		return
	}
	c := analyze.NewCase("nodefull", o.Resource.Name).From(from.ID)
	c.For("room", fact, score.WeightDecisive)
	c.For("healthy", "the node is ready, so this is about room and not about a fault", score.WeightSupporting)
	f.add(c, o, fmt.Sprintf("Node %s is full: %s", o.Resource.Name, why), model.CatNodeUnusable, model.SevWarning)
}

func volumes(f *found, o model.Observation, list []model.Observation) {
	for i, v := range list {
		if i == maxVolumes {
			return
		}
		name, age := text(v.Payload, "volume_name"), analyze.Span(number(v.Payload, "age_seconds"))
		if name == "" {
			name = "(inline)"
		}
		c := analyze.NewCase("nodevolume"+strconv.Itoa(i+1), o.Resource.Name).From(v.ID)
		claim := fmt.Sprintf("Volume %s cannot be attached to node %s", name, o.Resource.Name)
		if text(v.Payload, "problem") == "detach" {
			claim = fmt.Sprintf("Volume %s does not detach from node %s, so no other node can use it", name, o.Resource.Name)
			c.For("state", fmt.Sprintf("its VolumeAttachment is being deleted for %s", age), score.WeightDecisive)
		} else {
			c.For("state", fmt.Sprintf("its VolumeAttachment is %s old and not attached", age), score.WeightDecisive)
		}
		if msg := text(v.Payload, "message"); msg != "" {
			c.For("message", fmt.Sprintf("the driver %s says: %s", text(v.Payload, "driver"), analyze.Short(strings.TrimSpace(msg), 200)), score.WeightCorroborating)
		} else {
			c.For("silent", fmt.Sprintf("the driver %s left no error", text(v.Payload, "driver")), score.WeightContextual)
		}
		f.add(c, v, claim, model.CatVolumeAttach, model.SevHigh)
	}
}

var versionRE = regexp.MustCompile(`^v?1\.(\d+)`)

// Minor is the 34 in v1.34.2.
func Minor(v string) (int, bool) {
	m := versionRE.FindStringSubmatch(v)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// Behind is how many minor versions a kubelet may be older than the API server.
func Behind(kubelet int) int {
	if kubelet < 25 {
		return 2
	}
	return 3
}

// Virtual reports a node that no kubelet runs, such as the one of Azure Container
// Instances. Its version counts for itself, and nobody can upgrade it.
func Virtual(labels map[string]string, version string) bool {
	return labels["type"] == "virtual-kubelet" || strings.Contains(version, "-vk-")
}

func version(f *found, o model.Observation) {
	node, api := text(o.Payload, "kubelet_version"), text(o.Payload, "server_version")
	if o.Payload["virtual"] == true || Virtual(nil, node) {
		return
	}
	k, ok1 := Minor(node)
	s, ok2 := Minor(api)
	if !ok1 || !ok2 || k <= s && s-k <= Behind(k) {
		return
	}
	claim := fmt.Sprintf("The kubelet of node %s is newer than the API server (%s and %s), which Kubernetes does not support", o.Resource.Name, node, api)
	if k < s {
		claim = fmt.Sprintf("The kubelet of node %s is too old for the API server (%s and %s)", o.Resource.Name, node, api)
	}
	c := analyze.NewCase("nodeversion", o.Resource.Name)
	c.For("versions", fmt.Sprintf("kubelet %s, API server %s", node, api), score.WeightPrimary)
	c.For("policy", fmt.Sprintf("a kubelet may not be newer than the API server, and this one at most %d minor versions older", Behind(k)), score.WeightCorroborating)
	f.add(c, o, claim, model.CatNodeUnusable, model.SevWarning)
}

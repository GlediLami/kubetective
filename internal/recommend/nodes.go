package recommend

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// kubeletLog is the next place to look, because the API server does not have it.
const kubeletLog = "journalctl -u kubelet --since -1h"

var volumeOfRE = regexp.MustCompile(`^Volume (\S+) (cannot be attached|does not detach)`)

// closer points from a workload to the investigation of its node.
func closer(res *api.InvestigationResult, node string) string {
	if res.Incident.Target.Kind == "node" || !safeRE.MatchString(node) {
		return ""
	}
	return ". Look closer with " + Command(model.ResourceRef{Kind: "node", Name: node})
}

func nodeDown(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef) string {
	what := "the machine, the kubelet and the network of node " + at.Name
	switch {
	case strings.Contains(h.Claim, "container runtime"):
		what = "the container runtime on node " + at.Name
	case strings.Contains(h.Claim, "network plugin"):
		what = "the pod of the network plugin on node " + at.Name
	case strings.Contains(h.Claim, "shutting down"):
		return fmt.Sprintf("find out who shuts node %s down. If it is meant to stay, start it again", at.Name) + closer(res, at.Name)
	}
	if res.Incident.Target.Kind == "node" {
		return fmt.Sprintf("check %s. On the machine: %s", what, kubeletLog)
	}
	return "check " + what + closer(res, at.Name)
}

// goneRE finds the device that pods hold and the node does not list.
var goneRE = regexp.MustCompile(`ask for \S+ (\S+), and the node lists none`)

func nodeUnusable(res *api.InvestigationResult, h *model.Hypothesis, node string) string {
	kind, _, _ := strings.Cut(h.ID, ".")
	labels := labelsOf(h)
	switch kind {
	case "nodecordon":
		return fmt.Sprintf("find out why node %s was cordoned. If the reason is gone: kubectl uncordon %s", node, node)
	case "nodetaint":
		for _, o := range res.Observations {
			for _, t := range analyze.PayloadMaps(o.Payload, "taints") {
				key, _ := t["taint_key"].(string)
				if known := analyze.TaintOf(key); known.Next != "" && strings.Contains(labels["taint"], key) {
					return known.Next
				}
			}
		}
	case "nodedevice":
		if m := goneRE.FindStringSubmatch(h.Claim); m != nil {
			return fmt.Sprintf("find out why node %s does not list %s: kubectl describe node %s", node, m[1], node)
		}
		name, _, _ := strings.Cut(labels["capacity"], ":")
		return fmt.Sprintf("check the device plugin for %s and the driver on node %s: kubectl get pods -A --field-selector spec.nodeName=%s", name, node, node)
	case "nodeversion":
		if strings.Contains(h.Claim, "is newer than") {
			return "update the control plane first, then the nodes"
		}
		return fmt.Sprintf("update the kubelet of node %s, or replace the node", node)
	case "nodefull":
		return "add a node, or lower the requests of its pods. Their real use can be lower: kubectl top pods -A"
	case "nodepods":
		return fmt.Sprintf("compare node %s with another one: image, kernel, disk and network. To test it, cordon it and let one pod start elsewhere", node)
	}
	return ""
}

func nodeVolume(h *model.Hypothesis, node string) string {
	m := find(volumeOfRE, h.Claim)
	if m == nil {
		return ""
	}
	if m[2] == "does not detach" {
		return fmt.Sprintf("find the pod on node %s that still uses volume %s, and read the log of the CSI driver there", node, m[1])
	}
	return fmt.Sprintf("read the log of the CSI controller for volume %s, and what the message above names", m[1])
}

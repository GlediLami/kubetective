package recommend

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/analyze/configregression"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/who"
	"github.com/GlediLami/kubetective/pkg/api"
)

// For returns the recommendations for a result. Where the facts name the thing
// to change, the action names it too. The table stays the fallback.
func For(res *api.InvestigationResult) []model.Recommendation {
	top := score.Top(res.Hypotheses)
	if top == nil {
		return nil
	}
	target := subject(res, top)
	recs := ForTop(top, target)
	if top.Score != nil && top.Category == model.CatDNS && len(recs) == 0 {
		recs = nameLookup(res, top)
	}
	if len(recs) == 0 || top.Action != "" {
		return recs
	}
	name := concrete
	if _, paused := onPurpose(top); paused {
		name = held
	}
	a := name(res, top)
	if a != "" {
		recs[0].Action = a
	}
	if m := configregression.ManagerOf(res.Observations, names(top, res.Incident.Target)...); m != nil {
		// Only a commit says more than the sync that brought it.
		named := a != "" && (top.Category != model.CatConfig || labelsOf(top)["commit"] != "")
		InGit(&recs[0], top, target, m.Name, m.Revision, named)
	}
	if target != res.Incident.Target && !strings.Contains(recs[0].Action, target.String()) {
		recs[0].Action = fmt.Sprintf("for %s: %s", target, recs[0].Action)
	}
	return recs
}

// subject is the workload to act on: the target, or for a whole namespace the
// workload that the hypothesis is about. Without one it stays the namespace.
func subject(res *api.InvestigationResult, h *model.Hypothesis) model.ResourceRef {
	if res.Incident.Target.Kind != "namespace" {
		return res.Incident.Target
	}
	switch at := workloadOf(res, who.Subject(res, h)); at.Kind {
	case "pod", "deployment", "statefulset", "daemonset", "job", "cronjob":
		return at
	}
	return res.Incident.Target
}

// workloadOf is the owner of a pod, and anything else as it is.
func workloadOf(res *api.InvestigationResult, at model.ResourceRef) model.ResourceRef {
	if at.Kind == "pod" {
		if up := analyze.OwnerChain(res.Observations, at); len(up) > 0 {
			return up[0]
		}
	}
	return at
}

// names lists the names that a hypothesis is about: the target, unless that is a
// namespace, and the ones in its evidence IDs, such as crashloop.<pod>.waiting.
func names(h *model.Hypothesis, target model.ResourceRef) []string {
	var out []string
	if target.Kind != "namespace" {
		out = append(out, target.Name)
	}
	for _, id := range h.Evidence {
		first, last := strings.Index(id, "."), strings.LastIndex(id, ".")
		if first >= 0 && first < last {
			out = append(out, id[first+1:last])
		}
	}
	return out
}

var (
	missingRE = regexp.MustCompile(`^Missing (?:key "([^"]+)" in )?(\w+) "([^"]+)"`)
	downRE    = regexp.MustCompile(`because (\S+) is scaled to 0`)
	portsRE   = regexp.MustCompile(`^service (\S+) has port (.+) and not (\S+)$`)
	absentRE  = regexp.MustCompile(`service (\S+) does not exist, and this workload`)
	dnsPolRE  = regexp.MustCompile(`^NetworkPolicy (.+) keeps this pod from the cluster DNS`)
	policyRE  = regexp.MustCompile(`^NetworkPolicy (.+) blocks the connection to service ([^\s,]+)`)
	quotaRE   = regexp.MustCompile(`the quota (\S+) is used up`)
	accountRE = regexp.MustCompile(`the service account "([^"]+)" does not exist`)
	rightRE   = regexp.MustCompile(`^Missing permission: (.+) may not (.+) \(RBAC\)$`)
	commandRE = regexp.MustCompile(`the command ("[^"]+") does not exist in the image`)
	requestRE = regexp.MustCompile(`container (\S+) has no (\S+) request`)
	noSvcRE   = regexp.MustCompile(`^it sends traffic to Service (\S+), which does not exist`)
	noPortRE  = regexp.MustCompile(`^it sends traffic to port (\S+) of Service (\S+), which`)
	logLineRE = regexp.MustCompile(`^log: (".*")$`)
	rolledRE  = regexp.MustCompile(`which changed (.+)$`)
	shortRE   = regexp.MustCompile(`Insufficient ([\w./-]*\w)`)
	inUseRE   = regexp.MustCompile(`every (\S+) is in use, by (.+)$`)
	limitRE   = regexp.MustCompile(`(?:configured: |limit is )(\S+)$`)
)

func find(re *regexp.Regexp, s string) []string { return re.FindStringSubmatch(s) }

// labelsOf maps the last part of an evidence id to its text.
func labelsOf(h *model.Hypothesis) map[string]string {
	out := map[string]string{}
	for _, l := range h.Score.Lines {
		out[l.EvidenceID[strings.LastIndex(l.EvidenceID, ".")+1:]] = l.Label
	}
	return out
}

// concrete names what to change, or returns "" when the facts do not.
func concrete(res *api.InvestigationResult, h *model.Hypothesis) string {
	labels := labelsOf(h)
	at := who.Subject(res, h)
	switch h.Category {
	case model.CatMissingConfig, model.CatMissingSecret:
		if m := find(missingRE, h.Claim); m != nil && m[1] != "" {
			return fmt.Sprintf("add %s to %s %s", m[1], m[2], m[3])
		} else if m != nil {
			return fmt.Sprintf("create %s %s, or fix the name in the pod", m[2], m[3])
		}
	case model.CatMemory:
		if m := find(limitRE, labels["limit"]); m != nil {
			return fmt.Sprintf("raise the memory limit above %s, or make the application use less", m[1])
		}
	case model.CatCPU:
		if m := find(limitRE, labels["limit"]); m != nil {
			return fmt.Sprintf("raise the CPU limit above %s, or remove it", m[1])
		}
	case model.CatConfig:
		commit, _, _ := strings.Cut(labels["commit"], ":")
		if labels["diff"] != "" && commit != "" {
			return fmt.Sprintf("revert %s, or correct what it changed", commit)
		} else if commit != "" {
			return fmt.Sprintf("read the diff of %s, and revert it if it explains the failure", commit)
		} else if m := who.DeployRE.FindStringSubmatch(labels["gitops"]); m != nil && m[3] != "" {
			return fmt.Sprintf("roll back revision %s of %s in Git, if what it changed explains the failure", m[3], m[1])
		} else if m != nil {
			return fmt.Sprintf("roll back the last deploy of %s in Git, if what it changed explains the failure", m[1])
		} else if labels["gitops"] != "" {
			return fmt.Sprintf("compare %s with Git, and correct the one that is wrong", managed(at))
		}
	case model.CatCrashLoop, model.CatJob:
		again := ""
		if h.Category == model.CatJob {
			again = ", then create the Job again"
		}
		if m := find(rolledRE, labels["rollout"]); m != nil {
			return fmt.Sprintf("check the last rollout, which changed %s", m[1])
		}
		for _, key := range []string{"logs", "log"} {
			if m := find(logLineRE, labels[key]); m != nil && isError(m[1]) {
				return fmt.Sprintf("fix what the log names: %s%s", m[1], again)
			}
		}
		if at.Kind == "job" {
			return read("read why it exits", "logs", model.ResourceRef{Namespace: at.Namespace, Name: "job/" + at.Name}) + ". Then fix it" + again
		}
		if at.Kind == "pod" && safeRE.MatchString(at.Name) && safeRE.MatchString(at.Namespace) {
			previous := " --previous"
			if h.Category == model.CatJob {
				previous = ""
			}
			return fmt.Sprintf("read why it exits: kubectl logs %s -n %s%s. Then fix it%s", at.Name, at.Namespace, previous, again)
		}
	case model.CatImage:
		return pull(res, at, h)
	case model.CatContainerStart:
		if m := find(commandRE, h.Claim); m != nil {
			return fmt.Sprintf("fix the command %s, or use an image that has it", m[1])
		} else if strings.Contains(h.Claim, "runAsNonRoot") {
			return "use an image with a user that is not root, or set runAsUser"
		} else if strings.Contains(h.Claim, "CPU architecture") {
			return "build the image for the CPU architecture of the node"
		}
	case model.CatProbe:
		if labels["budget"] != "" {
			return "give the startup probe more time, with a higher failureThreshold"
		}
		return probe(h)
	case model.CatScheduling:
		return place(res, h, at)
	case model.CatService:
		if s, ok := strings.CutPrefix(labels["selector"], "selector: "); ok && labels["nomatch"] != "" {
			return fmt.Sprintf("fix the selector of Service %s. No pod has the labels %s", at.Name, s)
		} else if labels["port"] != "" {
			return fmt.Sprintf("fix the target port of Service %s, or give the container port that name", at.Name)
		} else if at.Kind == "service" {
			return fmt.Sprintf("find out why the pods of Service %s are not ready, and compare their labels with its selector", at.Name)
		}
	case model.CatScaledDown:
		if m := find(downRE, h.Claim); m != nil {
			return fmt.Sprintf("scale %s up, if it is meant to run", m[1])
		}
	case model.CatUpstream:
		if m := find(portsRE, labels["port"]); m != nil {
			return fmt.Sprintf("call service %s on port %s and not on %s", m[1], m[2], m[3])
		} else if m := find(absentRE, h.Claim); m != nil {
			return fmt.Sprintf("deploy service %s, or fix its name in this workload", m[1])
		} else if up, ok := who.Upstream(res, h); ok {
			return fmt.Sprintf("look at %s first, not at this workload", up)
		}
	case model.CatNetPolicy:
		if m := find(dnsPolRE, h.Claim); m != nil {
			return fmt.Sprintf("allow egress to port 53 in NetworkPolicy %s", m[1])
		} else if m := find(policyRE, h.Claim); m != nil {
			return fmt.Sprintf("allow the traffic to service %s in NetworkPolicy %s", m[2], m[1])
		}
	case model.CatCreateBlocked:
		if m := find(quotaRE, h.Claim); m != nil {
			return fmt.Sprintf("raise the quota %s, or ask for less in the pods", m[1])
		} else if m := find(accountRE, h.Claim); m != nil {
			return fmt.Sprintf("create the ServiceAccount %s, or fix its name in the workload", m[1])
		}
		return refused(h)
	case model.CatPermission:
		if m := find(rightRE, h.Claim); m != nil {
			return fmt.Sprintf("allow %s to %s, with a Role and a RoleBinding", m[1], m[2])
		}
	case model.CatRouting:
		if m := find(noSvcRE, labels["backend"]); m != nil {
			return fmt.Sprintf("point %s to a Service that exists. %s does not", at, m[1])
		} else if m := find(noPortRE, labels["port"]); m != nil {
			return fmt.Sprintf("use a port that Service %s has in %s. %s is not one", m[2], at, m[1])
		}
		return route(at, labels)
	case model.CatAutoscaling:
		if m := find(requestRE, h.Claim); m != nil {
			return fmt.Sprintf("add a %s request to container %s", m[2], m[1])
		}
		return metric(h, at)
	case model.CatNodeDown:
		return fmt.Sprintf("check the machine, the kubelet and the network of node %s", at.Name)
	}
	return other(res, h, at, labels)
}

func pull(res *api.InvestigationResult, at model.ResourceRef, h *model.Hypothesis) string {
	name, msg := "", h.Claim
	for _, o := range res.Observations {
		if o.Resource != at {
			continue
		}
		if img, _ := o.Payload["image"].(string); o.Kind == "container.spec" && name == "" {
			name = img
		}
		if m, _ := o.Payload["message"].(string); o.Kind == "container.waiting" {
			msg += "\n" + m
		}
	}
	if name == "" {
		return ""
	}
	switch analyze.PullProblem(msg) {
	case "missing", "name":
		return fmt.Sprintf("fix the image name or tag. The registry does not have %s", name)
	case "refused":
		if s, _ := analyze.PullSecrets(res.Observations, at); len(s) > 0 {
			return fmt.Sprintf("check the name of image %s and the pull secret %s", name, strings.Join(s, ", "))
		}
		return fmt.Sprintf("check the name of image %s, and whether its registry needs a login: a pull secret, or a role of the node", name)
	case "registry":
		return fmt.Sprintf("check whether the node reaches the registry of %s", name)
	case "never":
		return fmt.Sprintf("put image %s on the node, or change the pull policy Never", name)
	case "signature":
		return fmt.Sprintf("check the signature of image %s, and the policy of the node that refuses it", name)
	}
	if at.Kind != "pod" {
		return ""
	}
	return read(fmt.Sprintf("find out why image %s cannot be pulled", name), "describe pod", at)
}

func place(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef) string {
	for _, o := range res.Observations {
		if o.Kind != "scheduling.nodes" || o.Resource != at {
			continue
		}
		num := func(k string) int64 { n, _ := analyze.PayloadInt64(o.Payload, k); return n }
		if gates := analyze.PayloadStrings(o.Payload, "gates"); len(gates) > 0 {
			return fmt.Sprintf("find the controller that removes the scheduling gate %s, and read its log", strings.Join(gates, ", "))
		}
		if sel, _ := o.Payload["selector"].(string); num("matching") == 0 && sel != "" {
			return fmt.Sprintf("fix the node selector of the pod, or give a node the labels %s", sel)
		}
		for _, r := range analyze.PayloadMaps(o.Payload, "resources") {
			if offered, _ := analyze.PayloadInt64(r, "offered_by"); r["too_large"] == true && offered > 0 {
				return fmt.Sprintf("ask for less %v than %v, or add a larger node. The largest one has %v", r["name"], r["request"], r["largest"])
			} else if r["too_large"] == true {
				return fmt.Sprintf("check that a node has %v and that its device plugin runs", r["name"])
			}
		}
		if num("candidates") > 0 && num("open") == 0 {
			if nodes := analyze.PayloadStrings(o.Payload, "cordoned_nodes"); len(nodes) > 0 {
				return fmt.Sprintf("find out why %s is cordoned, then uncordon it", strings.Join(nodes, ", "))
			}
			if t := analyze.PayloadMaps(o.Payload, "untolerated"); len(t) > 0 {
				return fmt.Sprintf("add a toleration for %v if the pod may run there, or add other nodes", t[0]["taint"])
			}
		}
		if m := find(inUseRE, h.Claim); m != nil {
			return fmt.Sprintf("add a node with %s, or free one of those that %s uses", m[1], m[2])
		}
		return "add a node, or ask for less in the pod"
	}
	// Without the nodes only the message of the scheduler is left.
	m := shortRE.FindStringSubmatch(h.Claim)
	switch {
	case m != nil:
		return fmt.Sprintf("add a node with free %s, or ask for less %s in the pod", m[1], m[1])
	case strings.Contains(h.Claim, "node affinity/selector"):
		return "compare the node selector of the pod with the labels of the nodes: kubectl get nodes --show-labels"
	}
	return ""
}

// isError reports a log line that names an error, and not just the last one.
func isError(line string) bool {
	_, ok := analyze.ErrorLine(model.Observation{Payload: map[string]any{"lines": []string{line}}})
	return ok || strings.HasPrefix(line, `"panic:`)
}

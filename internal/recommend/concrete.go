package recommend

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/who"
	"github.com/GlediLami/kubetective/pkg/api"
)

// For returns the recommendations for a result. Where the facts name the thing
// to change, the action names it too. The table stays the fallback.
func For(res *api.InvestigationResult) []model.Recommendation {
	top := score.Top(res.Hypotheses)
	recs := ForTop(top, res.Incident.Target)
	if len(recs) == 0 || top.Action != "" {
		return recs
	}
	if _, paused := onPurpose(top); paused {
		return recs
	}
	if a := concrete(res, top); a != "" {
		recs[0].Action = a
	}
	return recs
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
	limitRE   = regexp.MustCompile(`(?:configured: |limit is )(\S+)$`)
)

func find(re *regexp.Regexp, s string) []string { return re.FindStringSubmatch(s) }

// concrete names what to change, or returns "" when the facts do not.
func concrete(res *api.InvestigationResult, h *model.Hypothesis) string {
	labels := map[string]string{}
	for _, l := range h.Score.Lines {
		labels[l.EvidenceID[strings.LastIndex(l.EvidenceID, ".")+1:]] = l.Label
	}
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
	case model.CatScheduling:
		return place(res, at)
	case model.CatService:
		if s, ok := strings.CutPrefix(labels["selector"], "selector: "); ok && labels["nomatch"] != "" {
			return fmt.Sprintf("fix the selector of Service %s. No pod has the labels %s", at.Name, s)
		} else if labels["port"] != "" {
			return fmt.Sprintf("fix the target port of Service %s, or give the container port that name", at.Name)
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
		} else if res.Who != nil && res.Who.Resource != "" {
			return fmt.Sprintf("look at %s first, not at this workload", res.Who.Resource)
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
	case model.CatAutoscaling:
		if m := find(requestRE, h.Claim); m != nil {
			return fmt.Sprintf("add a %s request to container %s", m[2], m[1])
		}
	case model.CatFailedUpdate:
		return update(res)
	case model.CatUpdateWaiting:
		target, _, _ := analyze.UpdateFacts(res.Observations)
		if on, _ := target.Payload["waits_for"].(string); on != "" {
			return lookAt(on)
		}
	case model.CatNodeDown:
		return fmt.Sprintf("check the machine, the kubelet and the network of node %s", at.Name)
	}
	return ""
}

// lookAt is the next command for another object, given as kind/namespace/name.
func lookAt(ref string) string {
	p := strings.Split(ref, "/")
	if len(p) != 3 || !safeRE.MatchString(p[1]) || !safeRE.MatchString(p[2]) || !safeRE.MatchString(p[0]) {
		return ""
	}
	return fmt.Sprintf("look at %s first: %s", ref, Command(model.ResourceRef{Kind: p[0], Namespace: p[1], Name: p[2]}))
}

// Command looks closer at an object: an investigation where there is one for the
// kind, and kubectl otherwise.
func Command(at model.ResourceRef) string {
	switch at.Kind {
	case "pod", "deployment", "statefulset", "daemonset", "job", "cronjob", "service", "ingress", "httproute", "gateway":
	default:
		if !model.IsUpdateKind(at.Kind) {
			return fmt.Sprintf("kubectl describe %s %s -n %s", at.Kind, at.Name, at.Namespace)
		}
	}
	return fmt.Sprintf("kubetective investigate %s/%s -n %s", at.Kind, at.Name, at.Namespace)
}

func update(res *api.InvestigationResult) string {
	target, failed, ok := analyze.UpdateFacts(res.Observations)
	if !ok {
		return ""
	}
	f := analyze.FailedUpdate(failed)
	source := failed.Resource.String()
	if s, _ := failed.Payload["source_object"].(string); s != "" && !analyze.IsUpdateSource(failed.Resource.Kind) {
		source = s
	}
	object := "the object"
	if f.Object.Name != "" {
		object = f.Object.String()
	}
	switch f.Class {
	case analyze.UpdateHealth:
		if f.Object.Name != "" && f.Object.Namespace != "" {
			return lookAt(f.Object.String())
		}
	case analyze.UpdateLogin:
		return fmt.Sprintf("check the credentials that %s uses, and whether they still have access", source)
	case analyze.UpdateUnreachable:
		return fmt.Sprintf("check the address in %s, and whether the controller reaches it", source)
	case analyze.UpdateNotFound:
		return "fix the chart, the version, the branch or the path that the message names, or publish it in the source"
	case analyze.UpdateNoSource:
		return fmt.Sprintf("check that %s exists and has content", source)
	case analyze.UpdateValues:
		return fmt.Sprintf("fix the values of %s, or the ConfigMap or Secret that they come from", target.Resource)
	case analyze.UpdateDecrypt:
		return fmt.Sprintf("check the decryption key of %s, and with which key the file was encrypted", target.Resource)
	case analyze.UpdateBuild:
		return "fix the manifests that the message names. Build them on your machine first to see the same error"
	case analyze.UpdateInvalid:
		return fmt.Sprintf("fix the field of %s that the message names", object)
	case analyze.UpdateImmutable:
		return fmt.Sprintf("take the change of that field back, or plan to create %s again", object)
	case analyze.UpdateForbidden:
		return "give the controller, or the ServiceAccount it uses, the right that the message names"
	case analyze.UpdateProject:
		return "allow it in the AppProject, or change the source, the destination or the kind in the update"
	case analyze.UpdatePolicy:
		return fmt.Sprintf("change %s so that the rule accepts it, or ask the owner of the rule", object)
	case analyze.UpdateWebhookDown:
		return "find the pods behind the webhook that the message names, and check why they do not answer"
	case analyze.UpdateNoKind:
		return "install the CRD first, or use the version that the cluster has"
	case analyze.UpdateTimeout:
		return "find what did not get ready in time: kubetective scan"
	case analyze.UpdateTest:
		return "read the log of the test pod of the chart"
	case analyze.UpdateNotSeen:
		return "check that the controller for this kind runs"
	case analyze.UpdateNotSynced:
		return "check the sync windows of the project, then sync the app"
	}
	return ""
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
		return fmt.Sprintf("check the name and the pull secret of image %s", name)
	case "registry":
		return fmt.Sprintf("check whether the node reaches the registry of %s", name)
	}
	return ""
}

func place(res *api.InvestigationResult, at model.ResourceRef) string {
	for _, o := range res.Observations {
		if o.Kind != "scheduling.nodes" || o.Resource != at {
			continue
		}
		num := func(k string) int64 { n, _ := analyze.PayloadInt64(o.Payload, k); return n }
		if len(analyze.PayloadStrings(o.Payload, "gates")) > 0 {
			return "find the controller that removes the scheduling gate, and read its log"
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
		return "add a node, or ask for less in the pod"
	}
	return ""
}

// isError reports a log line that names an error, and not just the last one.
func isError(line string) bool {
	_, ok := analyze.ErrorLine(model.Observation{Payload: map[string]any{"lines": []string{line}}})
	return ok || strings.HasPrefix(line, `"panic:`)
}

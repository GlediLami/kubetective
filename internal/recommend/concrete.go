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
	recs[0].Action = nameObject(res, top, recs[0].Action)
	if res.Incident.Target.Kind == "namespace" {
		recs = Named(recs, top, target)
	}
	return recs
}

// subject is the workload to act on: the target, or for a whole namespace the
// workload that the hypothesis is about. Without one it stays the namespace.
func subject(res *api.InvestigationResult, h *model.Hypothesis) model.ResourceRef {
	if res.Incident.Target.Kind != "namespace" {
		return res.Incident.Target
	}
	// Another fact can carry the name when none of the cited ones does.
	switch at := workloadOf(res, who.Subject(res, h)); at.Kind {
	case "pod", "deployment", "statefulset", "daemonset", "job", "cronjob":
		return at
	}
	return analyze.Subject(h, res.Incident.Target, res.Evidence, res.Observations)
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
	defaultRE = regexp.MustCompile(`the workload sets no ([\w-]+ \w+), so the number comes from a default`)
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
	fullRE    = regexp.MustCompile(`Insufficient |is in use|less than \S+ of \S+ left|has that many free|asks for \S+ of \S+, and the largest`)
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
	if a := foreignSetting(res, h, at); a != "" {
		return a
	}
	if a := logNames(res, h, at); a != "" {
		return a
	}
	switch h.Category {
	case model.CatMissingConfig, model.CatMissingSecret:
		if m := find(missingRE, h.Claim); m != nil && m[1] != "" {
			return fmt.Sprintf("add %s to %s %s", m[1], m[2], m[3])
		} else if m != nil {
			return fmt.Sprintf("create %s %s, or fix the name in the pod", m[2], m[3])
		}
	case model.CatMemory:
		if m := find(limitRE, labels["limit"]); m != nil {
			return fmt.Sprintf("raise the memory limit above %s in %s, or make the application use less", m[1], analyze.Workload(res.Observations, at))
		}
	case model.CatCPU:
		if m := find(limitRE, labels["limit"]); m != nil {
			return fmt.Sprintf("raise the CPU limit above %s in %s, or remove it", m[1], analyze.Workload(res.Observations, at))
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
		if a := stuck(res, at, labels); a != "" {
			return a
		}
		again := ""
		if h.Category == model.CatJob {
			again = ", then create the Job again"
		}
		if m := find(rolledRE, labels["rollout"]); m != nil {
			return fmt.Sprintf("check the last rollout of %s, which changed %s", analyze.Workload(res.Observations, at), m[1])
		}
		for _, key := range []string{"logs", "log"} {
			if m := find(logLineRE, labels[key]); m != nil && isError(m[1]) {
				if inClaim(h.Claim, m[1]) {
					return "fix what that line of the log names" + again
				}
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
			return fmt.Sprintf("read why it exits: kubectl logs %s%s -n %s%s. Then fix it%s", at.Name, crashingContainer(res, at), at.Namespace, previous, again)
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
		return probe(res, h, at)
	case model.CatScheduling:
		return place(res, h, at)
	case model.CatService:
		for _, d := range analyze.ListensElsewhere(res.Observations) {
			if h.ID != "serviceport."+d.Service.Name {
				continue
			}
			if d.Other() != "" {
				return fmt.Sprintf("set targetPort of service/%s to %s, or make the application listen on %s", d.Service.Name, d.Other(), strings.Join(d.Ports, ", "))
			}
			return fmt.Sprintf("find out on which port the application listens, and set targetPort of service/%s to it. It is %s now", d.Service.Name, strings.Join(d.Ports, ", "))
		}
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
			for _, d := range analyze.DeadDependencies(res.Observations)[at.String()] {
				if d.Service != m[1] || d.Setting == "" {
					continue
				}
				where := "in " + analyze.Workload(res.Observations, at)
				if d.ConfigMap != "" {
					where = "in ConfigMap " + d.ConfigMap
				}
				return fmt.Sprintf("correct %s %s, which holds the name %s, or create the Service %s", d.Setting, where, m[1], m[1])
			}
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
			if d := find(defaultRE, h.Claim); d != nil {
				return fmt.Sprintf("set an own %s in %s, lower the default in the LimitRange of namespace %s, or raise the quota %s", d[1], analyze.Workload(res.Observations, workloadOf(res, at)), at.Namespace, m[1])
			}
			return fmt.Sprintf("raise the quota %s, or ask for less in the pods", m[1])
		} else if m := find(accountRE, h.Claim); m != nil {
			return fmt.Sprintf("create the ServiceAccount %s, or fix its name in the workload", m[1])
		}
		return refused(res, h, at)
	case model.CatPermission:
		if m := find(rightRE, h.Claim); m != nil {
			kinds := "a Role and a RoleBinding"
			if strings.HasSuffix(m[2], "in the whole cluster") {
				kinds = "a ClusterRole and a ClusterRoleBinding"
			}
			return fmt.Sprintf("allow %s to %s, with %s", m[1], m[2], kinds)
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
	case model.CatFailedUpdate:
		return updateInGit(res)
	case model.CatUpdateWaiting:
		target, _, _ := analyze.UpdateFacts(res.Observations)
		if on, _ := target.Payload["waits_for"].(string); on != "" {
			return lookAt(on, "")
		}
	case model.CatNodeDown:
		return fmt.Sprintf("check the machine, the kubelet and the network of node %s", at.Name)
	}
	return other(res, h, at, labels)
}

// crashingContainer is the flag that picks the container, when the pod has several.
func crashingContainer(res *api.InvestigationResult, pod model.ResourceRef) string {
	names, crashed := map[string]bool{}, ""
	for _, o := range res.Observations {
		name, _ := o.Payload["container"].(string)
		if o.Resource != pod || !safeRE.MatchString(name) {
			continue
		}
		names[name] = true
		if o.Kind == "container.terminated" || o.Payload["reason"] == "CrashLoopBackOff" {
			crashed = name
		}
	}
	if len(names) < 2 || crashed == "" {
		return ""
	}
	return " -c " + crashed
}

// lookAt is the next command for another object, given as kind/namespace/name.
func lookAt(ref, group string) string {
	p := strings.Split(ref, "/")
	if len(p) != 3 || !safeRE.MatchString(p[1]) || !safeRE.MatchString(p[2]) || !safeRE.MatchString(p[0]) {
		return ""
	}
	at := model.ResourceRef{Kind: p[0], Namespace: p[1], Name: p[2]}
	if investigates(at.Kind) && !foreign(at.Kind, group) {
		return fmt.Sprintf("look at %s first: %s", ref, Command(at))
	}
	what := fmt.Sprintf("look at %s first", ref)
	if a := describe(what, at.Kind, group, at); a != what {
		return a
	}
	return what + ". The message does not name its API group, and this lists them: kubectl api-resources"
}

// investigates reports a kind that can be the target of an investigation.
func investigates(kind string) bool {
	switch kind {
	case "pod", "deployment", "statefulset", "daemonset", "job", "cronjob", "service", "ingress", "httproute", "gateway", "certificate":
		return true
	}
	return model.IsUpdateKind(kind)
}

// Command looks closer at an object: an investigation where there is one for the
// kind, and kubectl otherwise.
func Command(at model.ResourceRef) string {
	if !investigates(at.Kind) {
		return fmt.Sprintf("kubectl describe %s %s -n %s", at.Kind, at.Name, at.Namespace)
	}
	return fmt.Sprintf("kubetective investigate %s/%s -n %s", at.Kind, at.Name, at.Namespace)
}

// updateInGit adds where to change what an update brings. The controller applies it
// again and again, so a change in the cluster does not last.
func updateInGit(res *api.InvestigationResult) string {
	a := update(res)
	target, failed, ok := analyze.UpdateFacts(res.Observations)
	if !ok || a == "" {
		return a
	}
	switch analyze.FailedUpdate(failed).Class {
	case analyze.UpdateNotFound, analyze.UpdateValues, analyze.UpdateBuild, analyze.UpdateInvalid, analyze.UpdateImmutable, analyze.UpdatePolicy:
	default:
		return a
	}
	rev, _ := target.Payload["revision"].(string)
	good, _ := target.Payload["applied_revision"].(string)
	switch {
	case target.Resource.Kind != "kustomization" && target.Resource.Kind != "application":
		return a + ". If Git holds it, change it there, or revert the last change of it"
	case rev != "" && good != "" && rev != good:
		return a + fmt.Sprintf(". Change it in Git, or revert revision %s there", analyze.ShortRevision(rev))
	}
	return a + ". Change it in Git, or revert the last change there"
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
	if s := rolledBack(target, f); s != "" {
		return s
	}
	switch f.Class {
	case analyze.UpdateHealth, analyze.UpdateTimeout:
		if f.Object.Name != "" && f.Object.Namespace != "" {
			group, _ := failed.Payload["object_group"].(string)
			return lookAt(f.Object.String(), group)
		}
		if f.Class == analyze.UpdateTimeout {
			return fmt.Sprintf("find what of %s did not get ready in time: kubetective scan", target.Resource)
		}
	case analyze.UpdateLogin:
		return fmt.Sprintf("check the credentials that %s uses, and whether they still have access", source)
	case analyze.UpdateUnreachable:
		return fmt.Sprintf("check the address in %s, and whether the controller reaches it", source)
	case analyze.UpdateNotFound:
		return fmt.Sprintf("fix the chart, the version, the branch or the path of %s that the message names, or publish it in the source", target.Resource)
	case analyze.UpdateNoSource:
		return fmt.Sprintf("check that %s exists and has content", source)
	case analyze.UpdateValues:
		return fmt.Sprintf("fix the values of %s, or the ConfigMap or Secret that they come from", target.Resource)
	case analyze.UpdateDecrypt:
		return fmt.Sprintf("check the decryption key of %s, and with which key the file was encrypted", target.Resource)
	case analyze.UpdateToolDown, analyze.UpdateToolFull:
		if target.Resource.Kind == "application" {
			return "look at the repo-server of Argo CD: kubectl get pods -A -l app.kubernetes.io/name=argocd-repo-server"
		}
		return "look at the controllers of Flux: kubectl get pods -A -l app.kubernetes.io/part-of=flux"
	case analyze.UpdateBuild:
		if !f.Named {
			return fmt.Sprintf("build the manifests of %s on your machine, to see whether the same error comes there", target.Resource)
		}
		return fmt.Sprintf("fix the manifests of %s that the message names. Build them on your machine first to see the same error", target.Resource)
	case analyze.UpdateInvalid:
		return invalidField(f, object)
	case analyze.UpdateImmutable:
		return fmt.Sprintf("take the change of that field back, or plan to create %s again", object)
	case analyze.UpdateForbidden:
		return fmt.Sprintf("give the controller of %s, or the ServiceAccount it uses, the right that the message names", target.Resource)
	case analyze.UpdateProject:
		return fmt.Sprintf("allow it in the AppProject, or change the source, the destination or the kind in %s", target.Resource)
	case analyze.UpdatePolicy:
		return fmt.Sprintf("change %s so that the rule accepts it, or ask the owner of the rule", object)
	case analyze.UpdateWebhookDown:
		return fmt.Sprintf("find the pods behind the webhook that the message of %s names, and check why they do not answer", target.Resource)
	case analyze.UpdateNoKind:
		return fmt.Sprintf("install the CRD that %s needs first, or use the version that the cluster has", target.Resource)
	case analyze.UpdateTest:
		return fmt.Sprintf("read the log of the test pod of %s", target.Resource)
	case analyze.UpdateNotSeen:
		return fmt.Sprintf("check that the controller for %s runs", target.Resource)
	}
	return ""
}

func invalidField(f analyze.UpdateFault, object string) string {
	switch {
	case f.Field == "":
		return fmt.Sprintf("fix the field of %s that the message names", object)
	case f.Detail == "unknown":
		return fmt.Sprintf("correct or remove the field %s of %s. The API server does not know it", f.Field, object)
	case f.Detail == "required":
		return fmt.Sprintf("set %s of %s, which is required", f.Field, object)
	case f.Value == "":
		return fmt.Sprintf("fix %s of %s. The API server does not accept what it has now", f.Field, object)
	}
	return fmt.Sprintf("fix %s of %s. The API server does not accept %s", f.Field, object, analyze.CleanLine(f.Value))
}

// rolledBack is for a release that Flux took back because it did not get ready. The
// workload is the old one again, so looking at it shows nothing.
func rolledBack(target model.Observation, f analyze.UpdateFault) string {
	if f.Class != analyze.UpdateHealth && f.Class != analyze.UpdateTimeout {
		return ""
	}
	object, where := "", "the values or the chart"
	if f.Object.Name != "" {
		object = f.Object.String()
	}
	if s, _ := target.Payload["release_change"].(string); s != "" {
		where = s
	}
	switch target.Payload["remediation"] {
	case "rollback":
		s := fmt.Sprintf("look at what the update changed in %s of %s", where, target.Resource)
		if object != "" {
			s += ", because " + object + " did not get ready with it"
		}
		return s + ". Flux went back, so the old version runs now"
	case "uninstall":
		s := fmt.Sprintf("look at %s of %s", where, target.Resource)
		if object != "" {
			s += ", because " + object + " did not get ready with it"
		}
		return s + ". Flux removed the release after that, so nothing of it runs now"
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

// taintOf is the taint that keeps the pod away. One that somebody chose comes
// first, because the others go away with the problem of the node.
func taintOf(o model.Observation) string {
	first := ""
	for _, t := range analyze.PayloadMaps(o.Payload, "untolerated") {
		name, _ := t["taint"].(string)
		if !who.OfTheNode(name) {
			return name
		}
		if first == "" {
			first = name
		}
	}
	return first
}

func place(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef) string {
	if u, ok := analyze.UnseenPod(res.Observations, at); ok {
		return reachScheduler(u, analyze.Workload(res.Observations, at))
	}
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
				name, _ := r["name"].(string)
				largest, _ := r["largest"].(string)
				if i, ok := analyze.InjectedRequest(res.Observations, at, name, largest); ok {
					return ownValue(res, at, i, "lower", fmt.Sprintf("The largest node has %s", largest))
				}
				return fmt.Sprintf("ask for less %v than %v, or add a larger node. The largest one has %v", r["name"], r["request"], r["largest"])
			} else if r["too_large"] == true {
				return fmt.Sprintf("check that a node has %v and that its device plugin runs", r["name"])
			}
		}
		if num("candidates") > 0 && num("open") == 0 {
			if nodes := analyze.PayloadStrings(o.Payload, "cordoned_nodes"); len(nodes) > 0 {
				return fmt.Sprintf("find out why %s is cordoned, then uncordon it", strings.Join(nodes, ", "))
			}
			if t := taintOf(o); who.OfTheNode(t) {
				return fmt.Sprintf("find out what is wrong with the nodes that have the taint %s: kubectl describe nodes", t)
			} else if t != "" {
				return fmt.Sprintf("add a toleration for %s if the pod may run there, or add other nodes", t)
			}
		}
		if m := find(inUseRE, h.Claim); m != nil {
			return fmt.Sprintf("add a node with %s, or free one of those that %s uses", m[1], m[2])
		}
		if num("candidates") == 0 || fullRE.MatchString(h.Claim) {
			return "add a node, or ask for less in the pod"
		}
	}
	// Without the nodes only the message of the scheduler is left.
	m := shortRE.FindStringSubmatch(h.Claim)
	switch {
	case m != nil:
		return fmt.Sprintf("add a node with free %s, or ask for less %s in the pod", m[1], m[1])
	case strings.Contains(h.Claim, "node affinity/selector"):
		return "compare the node selector of the pod with the labels of the nodes: kubectl get nodes --show-labels"
	}
	return "read what the scheduler says about it" + describePod(at)
}

func describePod(at model.ResourceRef) string {
	if at.Kind != "pod" || !safeRE.MatchString(at.Name) || !safeRE.MatchString(at.Namespace) {
		return ""
	}
	return fmt.Sprintf(": kubectl describe pod %s -n %s", at.Name, at.Namespace)
}

func reachScheduler(u analyze.Unseen, owner string) string {
	switch {
	case u.Own:
		return fmt.Sprintf("check that the scheduler %s runs, or correct schedulerName in %s", u.Scheduler, owner)
	case u.Gone:
		return "start kube-scheduler again on the node of the control plane. Its manifest is usually /etc/kubernetes/manifests/kube-scheduler.yaml"
	case u.Pod != "" || u.Runs:
		return "find out why kube-scheduler does not work: kubectl logs -n kube-system -l component=kube-scheduler"
	}
	return "ask who runs the control plane why default-scheduler places no pods. Its own pods are not visible in this cluster"
}

// isError reports a log line that names an error, and not just the last one.
// inClaim reports whether the cause quotes a log line already. One of the two can be
// cut shorter than the other.
func inClaim(claim, quote string) bool {
	const enough = 40
	r := []rune(strings.TrimRight(quote, `"…`))
	return len(r) > 1 && strings.Contains(claim, string(r[:min(len(r), enough)]))
}

func isError(line string) bool {
	_, ok := analyze.ErrorLine(model.Observation{Payload: map[string]any{"lines": []string{line}}})
	return ok || strings.HasPrefix(line, `"panic:`)
}

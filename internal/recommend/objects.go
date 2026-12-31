package recommend

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/who"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The advice for causes outside of the workload, with the name of the object. The
// names come out of the claim and the evidence, because the analyzers put them
// there. When a sentence changes, the generic advice of the table is left.

var (
	probeRE     = regexp.MustCompile(`(Liveness|Readiness|Startup) probe failed`)
	unseenRE    = regexp.MustCompile(`because its (liveness|startup) probe fails\. The message of that probe was not seen`)
	allowsRE    = regexp.MustCompile(`The probe allows (\d+) s for an answer`)
	statusRE    = regexp.MustCompile(`statuscode: (\d+)`)
	hookDenyRE  = regexp.MustCompile(`the admission (webhook|policy) (\S+) denied the pod`)
	hookDownRE  = regexp.MustCompile(`the admission webhook ([^\s:]+) does not answer(: (?:the CA certificate|the certificate|its Certificate|the API server does not trust))?`)
	hookSvcRE   = regexp.MustCompile(`[iI]ts Service (\S+/\S+) `)
	rangeRE     = regexp.MustCompile(`outside the LimitRange of the namespace: (.+?)(?:, and the workload sets no .*)?$`)
	levelRE     = regexp.MustCompile(`breaks the Pod Security level "([^"]+)"`)
	priorityRE  = regexp.MustCompile(`the priority class (\S+) does not exist`)
	noGatewayRE = regexp.MustCompile(`^it attaches to Gateway (.+), which does not exist`)
	classRE     = regexp.MustCompile(`ingress class ("[^"]*") does not exist`)
	adapterRE   = regexp.MustCompile(`it cannot read (?:the metric )?(.+), because no metrics adapter serves the (\w+) metrics API`)
	noValuesRE  = regexp.MustCompile(`the metrics adapter knows no values for (?:the metric )?(.+)$`)
	maxRE       = regexp.MustCompile(`^Workload (.+) is pinned at the HPA maximum \((\d+) replicas\)`)
	askedRE     = regexp.MustCompile(`(?i)tried to allocate (\d[\d.]* ?\w+)`)
	freeRE      = regexp.MustCompile(`(?i)capacity of (\d[\d.]* ?\w+) of which (\d[\d.]* ?\w+) is free`)
	noClassRE   = regexp.MustCompile(`storageclass\S* "([^"]+)" not found`)
	attachedRE  = regexp.MustCompile(`^Volume (\S+) is still attached`)
	mountRE     = regexp.MustCompile(`^The node cannot mount the volume (\S+) of the pod`)
	initRE      = regexp.MustCompile(`init container (\S+) has not finished`)
	crRE        = regexp.MustCompile(`^(\S+) (\S+) (is not ready|has no status)`)
	operatorRE  = regexp.MustCompile(`^(.+), which looks like its operator, is down`)
	noneGoesRE  = regexp.MustCompile(`\((?:maxUnavailable 0%?|minAvailable 100%), `)
	drainRE     = regexp.MustCompile(`^The drain of node (\S+) cannot finish`)
	overlapRE   = regexp.MustCompile(`the PodDisruptionBudgets (.+) select the same pods`)
	partitionRE = regexp.MustCompile(`^partition (\d+)`)
	gateRE      = regexp.MustCompile(`readiness gate (\S+)`)
	apiRE       = regexp.MustCompile(`APIService (\S+) does not work`)
	stuckNodeRE = regexp.MustCompile(`^node (\S+) is not ready`)
	leftRE      = regexp.MustCompile(`finalizers remaining: (\S+)`)
	volumeRE    = regexp.MustCompile(`wrote more than (\S+) to emptyDir volume "([^"]+)"`)
	pressureRE  = regexp.MustCompile(`^Node (\S+) is under pressure \((.+)\)`)
	eaterRE     = regexp.MustCompile(`^Node ran out of (\S+) and evicted the pod, which used much more .*"[Cc]ontainer (\S+) was using (\S+), request is ([^\s,]+)`)
	evictedRE   = regexp.MustCompile(`^Node ran out of (\S+) and evicted`)
	zeroRE      = regexp.MustCompile(`(?:because )?(\w+/\S+) (?:behind service \S+ )?is scaled to 0`)
)

// other covers the categories that have one place each.
func other(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef, labels map[string]string) string {
	switch h.Category {
	case model.CatGPU:
		return gpu(res, h, at, labels)
	case model.CatHPA:
		if m := find(maxRE, h.Claim); m != nil {
			return fmt.Sprintf("raise maxReplicas of hpa/%s above %s, or find out why %s needs that many pods", at.Name, m[2], m[1])
		}
	case model.CatPVC:
		if a := provisioner(res, h); a != "" {
			return a
		}
		if m := find(noClassRE, h.Claim); m != nil {
			return fmt.Sprintf("create the StorageClass %s, or make the claim %s again with one that exists", m[1], at.Name)
		} else if strings.Contains(h.Claim, "no storage class is set") {
			return fmt.Sprintf("set storageClassName in the claim %s, or add a volume that fits it", at.Name)
		}
		return read("read why the claim "+at.Name+" does not bind", "describe pvc", at)
	case model.CatVolumeAttach:
		if at.Kind == "node" {
			return nodeVolume(h, at.Name)
		} else if m := find(attachedRE, h.Claim); m != nil {
			return fmt.Sprintf("find the node that still holds volume %s: kubectl get volumeattachments", m[1])
		} else if m := find(mountRE, h.Claim); m != nil {
			return read("read why volume "+m[1]+" cannot be mounted", "describe pod", at)
		} else if at.Kind == "pod" {
			return read("read why the node cannot use the volume", "describe pod", at)
		}
	case model.CatInit:
		if m := find(initRE, h.Claim); m != nil && safeRE.MatchString(m[1]) {
			return read("read what init container "+m[1]+" waits for", "logs -c "+m[1], at)
		} else if at.Kind == "pod" {
			return read("read what the init containers wait for", "logs --all-containers", at)
		}
	case model.CatLoadBalancer:
		if labels["failure"] != "" {
			return read("fix what the load balancer controller reports for Service "+at.Name, "describe service", at)
		} else if strings.Contains(h.Claim, "probably no load balancer controller") {
			return fmt.Sprintf("install a load balancer controller, or give Service %s another type. MetalLB is common on bare metal", at.Name)
		}
	case model.CatCertificate:
		for _, o := range res.Observations {
			if s := Issuer(o); s != "" && o.Resource.Kind == "certificate" && o.Resource.Name == at.Name {
				return s
			}
		}
		if strings.Contains(h.Claim, " expires on ") || strings.Contains(h.Claim, " expired on ") {
			return read("read why cert-manager does not renew Certificate "+at.Name, "describe "+plural["certificate"], at)
		}
		return read("read why cert-manager does not issue Certificate "+at.Name, "describe "+plural["certificate"], at)
	case model.CatCustomResource:
		return customResource(res, at, labels)
	case model.CatRollout:
		return rollout(at, labels["held"])
	case model.CatDrain:
		if m := find(overlapRE, h.Claim); m != nil {
			return fmt.Sprintf("keep one of the PodDisruptionBudgets %s for these pods. Delete the others, or change their selectors", m[1])
		} else if m := find(drainRE, h.Claim); m != nil && labels["unhealthy"] != "" {
			return fmt.Sprintf("repair the pods of PodDisruptionBudget %s that are not healthy, then drain node %s again", at.Name, m[1])
		} else if m != nil {
			return budgetStep(h.Claim, at.Name) + fmt.Sprintf(", then drain node %s again", m[1])
		}
	case model.CatReadinessGate:
		if m := find(gateRE, h.Claim); m != nil {
			return fmt.Sprintf("check the controller that sets the condition %s, usually the one of the load balancer", m[1])
		}
	case model.CatTerminating:
		return terminating(h, labels)
	case model.CatStorage:
		if strings.HasPrefix(h.ID, "diskfull.") {
			return diskFull(res, at, labels)
		}
		if m := find(volumeRE, h.Claim); m != nil {
			return fmt.Sprintf("raise the sizeLimit of volume %s above %s, or make the application write less", m[2], m[1])
		} else if h.Claim == "The kubelet evicted the pod" {
			return read("find out why the kubelet evicted the pod", "describe pod", at)
		}
	case model.CatNode:
		if m := find(eaterRE, h.Claim); m != nil {
			return fmt.Sprintf("find out why container %s uses %s, and give it a %s request and limit that fit (its request is %s)", m[2], m[3], m[1], m[4])
		}
		if strings.HasPrefix(h.ID, "nodeoom.") {
			return fmt.Sprintf("give the pods on node %s memory requests that fit, or add a node. The kernel log of the node names the process", at.Name)
		} else if m := find(pressureRE, h.Claim); m != nil {
			return fmt.Sprintf("find what fills node %s (%s), and move it or add a node", m[1], m[2]) + closer(res, m[1])
		} else if m := find(evictedRE, h.Claim); m != nil {
			if n := nodeOf(res, at); n != "" {
				return fmt.Sprintf("find what uses the %s of node %s, and move it or add a node", m[1], n) + closer(res, n)
			}
		}
	case model.CatNetwork:
		if n := nodeOf(res, at); strings.Contains(h.Claim, "network plugin") && safeRE.MatchString(n) {
			return fmt.Sprintf("check the network plugin on node %s: kubectl get pods -A --field-selector spec.nodeName=%s", n, n)
		}
	case model.CatSuspended:
		return fmt.Sprintf("set spec.suspend to false in %s, if it is meant to run", at)
	}
	return ""
}

var (
	activeRE  = regexp.MustCompile(`^job/(\S+) is active since`)
	sidecarRE = regexp.MustCompile(`^container (\S+) still runs$`)
)

// stuck is the advice for a Job that does not end.
func stuck(res *api.InvestigationResult, at model.ResourceRef, labels map[string]string) string {
	owner := analyze.Workload(res.Observations, at)
	if m := find(sidecarRE, labels["sidecar"]); m != nil {
		return fmt.Sprintf("make %s a native sidecar in %s, which is an init container with restartPolicy Always, or let it end with the work", m[1], owner)
	} else if m := find(activeRE, labels["active"]); m != nil {
		return read("read why the run does not end", "logs", model.ResourceRef{Namespace: at.Namespace, Name: "job/" + m[1]}) +
			fmt.Sprintf(". Then delete job/%s, and set activeDeadlineSeconds in the job template of %s", m[1], owner)
	} else if labels["replaced"] != "" {
		return fmt.Sprintf("give the runs of %s more time in its schedule, or find out what makes them slow", owner)
	}
	return ""
}

// provisioner is the advice for a claim that waits for whoever makes its volume.
func provisioner(res *api.InvestigationResult, h *model.Hypothesis) string {
	labels := labelsOf(h)
	for _, o := range res.Observations {
		p, ok := analyze.ProvisionerOf(o)
		if !ok || o.Resource.Name != who.Subject(res, h).Name || labels["provisioner"] == "" && labels["provisionerdown"] == "" {
			continue
		}
		at := "deployment/" + p.Namespace + "/" + strings.TrimPrefix(p.Workload, "deployment/")
		switch {
		case p.Problem == "scaled to 0":
			return fmt.Sprintf("scale %s in %s up again. No claim gets a volume from %s without it", p.Workload, p.Namespace, p.Name)
		case p.Problem != "":
			return lookAt(at, "")
		case p.Workload != "":
			return read("read why "+p.Workload+" makes no volume", "logs", model.ResourceRef{Namespace: p.Namespace, Name: p.Workload})
		}
		return fmt.Sprintf("find the pods of the provisioner %s, and check that they run: kubectl get pods -A", p.Name)
	}
	return ""
}

// read adds a command that only reads, when the names are safe to paste.
func read(what, verb string, at model.ResourceRef) string {
	if !safeRE.MatchString(strings.TrimPrefix(strings.TrimPrefix(at.Name, "job/"), "deployment/")) || at.Namespace != "" && !safeRE.MatchString(at.Namespace) {
		return what
	}
	return fmt.Sprintf("%s: kubectl %s %s%s", what, verb, at.Name, in(at.Namespace))
}

func probe(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef) string {
	if m := find(unseenRE, h.Claim); m != nil && at.Kind == "pod" {
		return read(fmt.Sprintf("read what the %s probe says", m[1]), "describe pod", at)
	}
	m := find(probeRE, h.Claim)
	if m == nil {
		return ""
	}
	name := strings.ToLower(m[1]) + " probe"
	if s := find(statusRE, h.Claim); s != nil {
		return fmt.Sprintf("find out why the application answers its %s with status %s, or fix the path of the probe", name, s[1])
	}
	if strings.Contains(h.Claim, "connection refused") {
		slow := "add a startup probe"
		if hasStartupProbe(res, at) {
			slow = "raise failureThreshold of its startup probe"
		}
		return fmt.Sprintf("fix the port of the %s, or make the application listen on it. If it starts slowly, %s", name, slow)
	}
	if s := find(allowsRE, h.Claim); s != nil {
		return fmt.Sprintf("find out why the %s gets no answer within %s s. If that check only needs longer, raise timeoutSeconds of the probe in %s, or let it ask a cheaper path or command", name, s[1], analyze.Workload(res.Observations, at))
	}
	if node := nodeOf(res, at); analyze.TimedOut(h.Claim) && safeRE.MatchString(node) {
		return fmt.Sprintf("find out why the %s gets no answer in time: the application is slow, or its node is. Look at the node: %s", name, Command(model.ResourceRef{Kind: "node", Name: node}))
	}
	return ""
}

func hasStartupProbe(res *api.InvestigationResult, at model.ResourceRef) bool {
	for _, o := range res.Observations {
		for _, p := range analyze.PayloadMaps(o.Payload, "probes") {
			if o.Resource == at && p["type"] == "startup" {
				return true
			}
		}
	}
	return false
}

// logNames is the advice when the log names a setting of the pod or a failed call. That
// comes before the last rollout, which only came first.
func logNames(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef) string {
	owner := analyze.Workload(res.Observations, at)
	if f, ok := who.FaultOf(res, h); ok {
		object := f.Kind + " " + f.Name
		path := f.Path
		if path == "" {
			path = "what it writes"
		}
		switch f.Key {
		case "configfile":
			return fmt.Sprintf("correct key %s in %s in namespace %s, then restart %s", f.File, object, at.Namespace, owner)
		case "missingfile":
			return fmt.Sprintf("add %s to %s in namespace %s, or fix the path in %s", f.File, object, at.Namespace, owner)
		case "readonly":
			if f.Name != "" {
				return fmt.Sprintf("put %s on a volume of its own in %s, for example an emptyDir. A mount of %s is always read-only", path, owner, object)
			}
			return fmt.Sprintf("put %s on a volume in %s, for example an emptyDir, or take readOnlyRootFilesystem back there", path, owner)
		case "denied":
			return fmt.Sprintf("give the process the right to use %s, or take the change of the security context back in %s", path, owner)
		}
	}
	if a := logFault(res, h, at, owner); a != "" {
		return a
	}
	u, ok := analyze.UnreachedCalls(res.Observations)[at.String()]
	labels := labelsOf(h)
	if !ok || u.Target == "" || labels["call"] == "" && h.Category != model.CatCrashLoop {
		return ""
	}
	if u.Lookup {
		return fmt.Sprintf("check whether the name %s exists, and where %s gets it from", u.Target, owner)
	}
	if name, ns := u.Service(); name != "" {
		return lookAt("service/"+ns+"/"+name, "")
	}
	if u.Outside() {
		return fmt.Sprintf("test the connection to %s from another pod and from outside of the cluster, and ask its owner. %s cannot work without it", u.Target, owner)
	}
	return fmt.Sprintf("test the connection to %s from another pod, and find out what should answer there. %s cannot work without it", u.Target, owner)
}

// foreignSetting is the advice for a value that the workload does not set itself.
func foreignSetting(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef) string {
	i, ok := who.InjectedIn(res, h)
	if !ok {
		return ""
	}
	return ownValue(res, at, i, "raise", "")
}

// ownValue says where a value from outside of the workload can be changed. how is what
// has to happen to the number.
func ownValue(res *api.InvestigationResult, at model.ResourceRef, i analyze.Injection, how, why string) string {
	owner := analyze.Workload(res.Observations, at)
	own := fmt.Sprintf("set an own %s in %s", i.Field, owner)
	out := ""
	switch {
	case i.Field == "container":
		return fmt.Sprintf("find what adds the container %s to the pods of %s, and change it there", i.Container, owner)
	case i.By == "LimitRange" && i.Name != "":
		out = fmt.Sprintf("%s, or %s the default in limitrange/%s", own, how, i.Name)
	case i.By == "LimitRange":
		out = fmt.Sprintf("%s, or %s the default in the LimitRange of namespace %s: kubectl get limitranges%s", own, how, at.Namespace, in(at.Namespace))
	case i.By != "":
		out = fmt.Sprintf("%s the %s that %s allows for %s", how, i.Field, i.Source(), owner)
	case i.Changed:
		out = fmt.Sprintf("compare the %s of the pod with %s, and find what changes it", i.Field, owner)
	default:
		out = fmt.Sprintf("%s, or find the webhook that adds it", own)
	}
	if why != "" {
		out += ". " + why
	}
	return out
}

// budgetStep is the way out for a budget that allows no eviction. More pods help only one
// that is counted and that needs a number of them.
func budgetStep(claim, name string) string {
	switch {
	case strings.Contains(claim, "another budget selects"):
		return fmt.Sprintf("keep one budget for each pod of PodDisruptionBudget %s", name)
	case strings.Contains(claim, "has not counted its pods"), strings.Contains(claim, "still counts pods"):
		return fmt.Sprintf("find out why kube-controller-manager does not count the pods of PodDisruptionBudget %s. More pods do not help. Its log says more: kubectl logs -n kube-system -l component=kube-controller-manager. A managed cluster hides it, so ask its provider", name)
	case strings.Contains(claim, "cannot count its pods"):
		return fmt.Sprintf("repair the selector of PodDisruptionBudget %s", name)
	case strings.Contains(claim, "counts only pods of a controller"):
		return fmt.Sprintf("give PodDisruptionBudget %s a whole number as minAvailable, or run the pods with a controller such as a Deployment", name)
	case noneGoesRE.MatchString(claim):
		return fmt.Sprintf("let PodDisruptionBudget %s allow one pod to go, such as maxUnavailable 1. More pods do not help. Wait until it is counted", name)
	}
	return fmt.Sprintf("run one more pod behind PodDisruptionBudget %s, wait until it is ready", name)
}

func refused(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef) string {
	if m := find(hookDenyRE, h.Claim); m != nil {
		return fmt.Sprintf("change what the admission %s %s refuses, or ask its owner", m[1], m[2])
	} else if m := find(hookDownRE, h.Claim); m != nil {
		if m[2] != "" {
			return hookCertificate(res, h.Claim, m[1])
		} else if a := behindHook(res, m[1]); a != "" {
			return a + fmt.Sprintf(". The admission webhook %s needs it", m[1])
		} else if s := find(hookSvcRE, h.Claim); s != nil {
			return fmt.Sprintf("repair service/%s first. The admission webhook %s needs it", s[1], m[1])
		}
		return fmt.Sprintf("repair the service behind the admission webhook %s", m[1])
	} else if m := find(levelRE, h.Claim); m != nil {
		return fmt.Sprintf("make the pod fit the Pod Security level %s in %s, or ask for another level on the namespace", m[1], analyze.Workload(res.Observations, workloadOf(res, at)))
	} else if m := find(rangeRE, h.Claim); m != nil {
		w := analyze.Workload(res.Observations, workloadOf(res, at))
		how := fmt.Sprintf("make the pods of %s fit the LimitRange of namespace %s (%s), or change it", w, at.Namespace, m[1])
		if d := find(defaultRE, h.Claim); d != nil {
			how = fmt.Sprintf("set an own %s in %s that fits the LimitRange of namespace %s (%s), or change its default", d[1], w, at.Namespace, m[1])
		}
		return how + ": kubectl describe limitranges" + in(at.Namespace)
	} else if m := find(priorityRE, h.Claim); m != nil {
		return fmt.Sprintf("create the PriorityClass %s, or fix its name in the workload", m[1])
	}
	return ""
}

var (
	hookNameRE  = regexp.MustCompile(`is not made for the name (\S+)`)
	hookTrustRE = regexp.MustCompile(`certificate of (?:its Service (\S+?)|its Service)(?:,|$| expired| is not)`)
)

// hookCertificate names both ends: the certificate of the server and the caBundle that
// has to hold its CA.
func hookCertificate(res *api.InvestigationResult, claim, hook string) string {
	config, several := "its webhook configuration", ""
	for _, o := range res.Observations {
		if o.Kind != "webhook.state" || o.Payload["webhook"] != hook {
			continue
		}
		ref := o.Resource.Kind + "/" + o.Resource.Name
		if several != "" && several != ref {
			config = "its webhook configuration"
			break
		}
		config, several = ref, ref
	}
	server := "its server"
	if m := find(hookTrustRE, claim); m != nil && m[1] != "" {
		server = "service/" + m[1]
	}
	switch m := find(hookNameRE, claim); {
	case m != nil:
		return fmt.Sprintf("repair the certificate of the admission webhook %s: make one for the name %s, and check that the caBundle in %s holds its CA", hook, m[1], config)
	case strings.Contains(claim, "expired") || strings.Contains(claim, "is not valid yet"):
		return fmt.Sprintf("renew the certificate of the admission webhook %s, and check that the caBundle in %s holds the CA of the new one", hook, config)
	}
	return fmt.Sprintf("repair the certificate of the admission webhook %s: the caBundle in %s has to hold the CA that signed the certificate of %s", hook, config, server)
}

// behindHook is the advice for the workload that should answer for a webhook. Without
// one, the Service is all there is to name.
func behindHook(res *api.InvestigationResult, hook string) string {
	for _, o := range res.Observations {
		if o.Kind != "webhook.state" || o.Payload["webhook"] != hook {
			continue
		}
		if a := BehindWebhook(o); a != "" {
			return a
		}
	}
	return ""
}

// BehindWebhook is the same for the state of one webhook.
func BehindWebhook(o model.Observation) string {
	if ref, _ := o.Payload["scaled_down"].(string); ref != "" {
		if p := strings.Split(ref, "/"); len(p) == 3 {
			return fmt.Sprintf("scale %s/%s in %s up again", p[0], p[2], p[1])
		}
	}
	for _, ref := range analyze.PayloadStrings(o.Payload, "backed_by") {
		if kind, _, _ := strings.Cut(ref, "/"); kind != "pod" && investigates(kind) {
			return lookAt(ref, "")
		}
	}
	return ""
}

// Issuer is the step for a certificate whose issuer is the fault, or "".
func Issuer(o model.Observation) string {
	issuer, _ := o.Payload["issuer"].(string)
	_, issued := analyze.PayloadInt64(o.Payload, "seconds_left")
	ref := strings.Split(issuer, "/")
	switch o.Payload["issuer_state"] {
	case "missing":
		if ref[0] == "clusterissuer" && !issued {
			return fmt.Sprintf("name an issuer that exists in Certificate %s, or create %s", o.Resource.Name, issuer)
		}
		return fmt.Sprintf("create %s again, or name an issuer that exists in Certificate %s", issuer, o.Resource.Name)
	case "not-ready":
		at := model.ResourceRef{Name: ref[len(ref)-1]}
		if len(ref) == 3 {
			at.Namespace = ref[1]
		}
		return read(fmt.Sprintf("repair %s. Then cert-manager tries Certificate %s again by itself. Read why it is not ready", issuer, o.Resource.Name), "describe "+ref[0]+"s.cert-manager.io", at)
	}
	return ""
}

func route(at model.ResourceRef, labels map[string]string) string {
	if m := find(noGatewayRE, labels["gateway"]); m != nil {
		return fmt.Sprintf("create Gateway %s, or fix its name in %s", m[1], at)
	} else if m := find(classRE, labels["class"]); m != nil {
		return fmt.Sprintf("fix the ingress class %s of %s, or install the controller for it", m[1], at)
	}
	return ""
}

var scaleTargetRE = regexp.MustCompile(`(?:its|the) target (?:is )?((\S+) [^\s,]+?)(?:\.? |, |$)`)

// scaleTarget repairs an autoscaler whose target is not there. A similar name is a hint
// and stays behind the step.
func scaleTarget(h *model.Hypothesis, at model.ResourceRef, labels map[string]string) string {
	m := find(scaleTargetRE, h.Claim)
	if labels["target"] == "" || m == nil {
		return ""
	}
	out := ""
	switch {
	case strings.Contains(h.Claim, "was not checked"):
		return fmt.Sprintf("check that %s exists in namespace %s, and correct scaleTargetRef of hpa/%s if it does not", m[1], at.Namespace, at.Name)
	case strings.Contains(h.Claim, "has no scale"):
		return fmt.Sprintf("point hpa/%s at a kind that has replicas, such as a Deployment, or remove it", at.Name)
	case strings.Contains(h.Claim, "has no kind"):
		out = fmt.Sprintf("set the correct kind and apiVersion in scaleTargetRef of hpa/%s", at.Name)
		if thirdPartyRE.MatchString(h.Claim) {
			out += ", or install the program that brings the kind " + m[2]
		}
	default:
		out = fmt.Sprintf("set scaleTargetRef of hpa/%s to a workload that exists, or bring %s back", at.Name, m[1])
	}
	if s := labels["similar"]; s != "" {
		out += ". " + s
	}
	return out
}

var thirdPartyRE = regexp.MustCompile(`in the API group \S+\.`)

func metric(h *model.Hypothesis, at model.ResourceRef) string {
	if m := find(adapterRE, h.Claim); m != nil {
		return fmt.Sprintf("install a metrics adapter that serves %s in the %s metrics API, or use another metric in hpa/%s", m[1], m[2], at.Name)
	} else if m := find(noValuesRE, h.Claim); m != nil {
		return fmt.Sprintf("fix the name of %s in hpa/%s, or make the application report it", m[1], at.Name)
	} else if strings.Contains(h.Claim, "the resource metrics API does not answer") {
		return "repair metrics-server: kubectl describe apiservice v1beta1.metrics.k8s.io"
	}
	return ""
}

func gpu(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef, labels map[string]string) string {
	line, node := labels["line"], nodeOf(res, at)
	switch {
	case strings.Contains(h.Claim, "memory of the GPU is full"):
		room := ""
		if m := find(askedRE, line); m != nil {
			room = " It asked for " + m[1]
			if f := find(freeRE, line); f != nil {
				room += ", and " + f[2] + " of " + f[1] + " were free"
			}
		}
		return fmt.Sprintf("use a smaller model or batch in %s, or a GPU with more memory.%s", at, room)
	case strings.Contains(h.Claim, "does not ask for one"):
		return fmt.Sprintf("add a GPU to the resource limits of %s, for example nvidia.com/gpu: 1", at)
	case node == "":
		return ""
	case strings.Contains(h.Claim, "does not pass it on"):
		return fmt.Sprintf("check the GPU driver and the container runtime of node %s", node)
	case strings.Contains(h.Claim, "does not fit the CUDA version"):
		return fmt.Sprintf("use an image for the GPU driver of node %s, or update that driver", node)
	}
	return ""
}

func customResource(res *api.InvestigationResult, at model.ResourceRef, labels map[string]string) string {
	cr := find(crRE, labels["state"])
	if cr == nil {
		return ""
	}
	name := cr[1] + " " + cr[2]
	if m := find(operatorRE, labels["operator"]); m != nil {
		return fmt.Sprintf("repair the operator %s first. It looks after %s", m[1], name)
	} else if cr[3] == "has no status" {
		return fmt.Sprintf("find the operator for %s, and check that it runs", name)
	}
	group := ""
	for _, o := range res.Observations {
		if o.Kind == "customresource.state" && o.Payload["cr_kind"] == cr[1] && o.Payload["cr_name"] == cr[2] {
			group, _ = o.Payload["group"].(string)
		}
	}
	return describe("fix what "+name+" reports", cr[1], group, model.ResourceRef{Namespace: at.Namespace, Name: cr[2]})
}

// describe reads an object of any kind. Several tools have a kind Cluster or
// Certificate, and without the group kubectl takes one of them.
func describe(what, kind, group string, at model.ResourceRef) string {
	kind = strings.ToLower(kind)
	full := !builtIn[kind] || foreign(kind, group)
	if !safeRE.MatchString(kind) || full && !safeRE.MatchString(group) {
		return what
	}
	if full {
		kind += "." + group
	}
	return read(what, "describe "+kind, at)
}

// foreign reports a kind of another tool that has a well-known name, such as the
// Service of Knative or the Gateway of Istio.
func foreign(kind, group string) bool {
	switch kind {
	case "service":
		return group != ""
	case "certificate":
		return group != "" && group != "cert-manager.io"
	case "gateway", "httproute":
		return group != "" && group != "gateway.networking.k8s.io"
	case "ingress":
		return group != "" && group != "networking.k8s.io"
	}
	return false
}

// builtIn are the kinds that kubectl finds without a group.
var builtIn = map[string]bool{
	"pod": true, "service": true, "configmap": true, "secret": true, "serviceaccount": true, "persistentvolumeclaim": true, "replicationcontroller": true,
	"deployment": true, "statefulset": true, "daemonset": true, "replicaset": true, "job": true, "cronjob": true, "ingress": true, "networkpolicy": true,
	"horizontalpodautoscaler": true, "poddisruptionbudget": true, "role": true, "rolebinding": true, "resourcequota": true, "limitrange": true,
}

func rollout(at model.ResourceRef, held string) string {
	const when = ", if the new version should go out"
	if m := find(partitionRE, held); m != nil {
		return fmt.Sprintf("lower the partition of %s below %s%s", at, m[1], when)
	} else if strings.Contains(held, "OnDelete") {
		return fmt.Sprintf("delete the old pods of %s one by one%s", at, when)
	} else if strings.Contains(held, "paused") {
		return fmt.Sprintf("resume %s%s", at, when)
	}
	return ""
}

func terminating(h *model.Hypothesis, labels map[string]string) string {
	const byHand = ". Do not remove the finalizer by hand"
	if m := find(apiRE, h.Claim); m != nil {
		return fmt.Sprintf("repair APIService %s, or delete it if nothing uses it any more", m[1])
	} else if m := find(stuckNodeRE, labels["node"]); m != nil {
		return fmt.Sprintf("bring node %s back, or remove it from the cluster if it is gone", m[1])
	} else if m := find(leftRE, labels["conditions"]); m != nil {
		return fmt.Sprintf("find the controller for the finalizer %s, and read its log%s", m[1], byHand)
	} else if f, ok := strings.CutPrefix(labels["finalizers"], "finalizer: "); ok {
		return fmt.Sprintf("find the controller for the finalizer %s, and read its log%s", f, byHand)
	}
	return ""
}

// nameLookup is the advice for a DNS failure.
func nameLookup(res *api.InvestigationResult, h *model.Hypothesis) []model.Recommendation {
	r := rule{Action: "check the name that the log cannot resolve, and the DNS settings of the pod", Risk: model.RiskLow,
		Reason: "the cluster DNS was not seen to be down"}
	if strings.HasPrefix(h.ID, "hostdns.") {
		r.Action = fmt.Sprintf("set dnsPolicy to ClusterFirstWithHostNet in %s, or turn hostNetwork off", analyze.Workload(res.Observations, who.Subject(res, h)))
		r.Reason = "with hostNetwork, dnsPolicy ClusterFirst means the DNS of the node, and that one does not know the services of the cluster"
	} else if labelsOf(h)["coredns"] != "" {
		action := "repair the cluster DNS: kubectl get pods -n kube-system -l k8s-app=kube-dns"
		if d := analyze.DNSState(res.Observations); d.Zero {
			action = fmt.Sprintf("scale %s in %s up again. Nothing answers name lookups without it", d.Workload, d.Namespace)
		} else if d.Workload != "" {
			at := model.ResourceRef{Namespace: d.Namespace, Name: d.Pod}
			if at.Name == "" {
				at.Name = d.Workload
			}
			action = read(fmt.Sprintf("repair %s in %s, and read why it fails", d.Workload, d.Namespace), "logs", at)
		}
		r = rule{Action: action, Risk: model.RiskHigh,
			Reason: "nothing in the cluster can resolve names without it - restarting this workload does not help"}
	}
	return []model.Recommendation{{ID: "rec-dns-" + res.Incident.Target.Name, Action: r.Action, Risk: r.Risk, Reason: r.Reason, Evidence: h.Evidence}}
}

// held names who holds the workload back, for what is paused on purpose and for a
// GitOps tool that shows no change.
func held(res *api.InvestigationResult, h *model.Hypothesis) string {
	labels, at := labelsOf(h), who.Subject(res, h)
	const leave = ". Do not change spec.suspend of the Job"
	workload := ""
	if m := find(zeroRE, h.Claim); m != nil {
		workload = m[1]
	}
	switch {
	case labels["deactivated"] != "", neverAdmitted(h):
		return ""
	case labels["queue"] != "":
		if _, queue, ok := strings.Cut(labels["queue"], "queue-name is "); ok {
			return fmt.Sprintf("wait for the queue %s, or look at its quota and at what is ahead (kubectl get workloads.kueue.x-k8s.io%s)%s", queue, in(at.Namespace), leave)
		}
	case labels["managedby"] != "":
		return "read the log of the controller " + strings.TrimPrefix(labels["managedby"], "spec.managedBy is ") + leave
	case labels["controller"] != "":
		kind, name, ok := strings.Cut(strings.TrimPrefix(labels["controller"], "its controller is "), " ")
		if ok && safeRE.MatchString(strings.ToLower(kind)) {
			group := ""
			for _, o := range res.Observations {
				if o.Resource == at && o.Payload["held_by"] == name {
					group, _ = o.Payload["held_by_group"].(string)
				}
			}
			return describe("read what "+kind+" "+name+" waits for", kind, group, model.ResourceRef{Namespace: at.Namespace, Name: name}) + leave
		}
	case labels["idle"] != "" && workload != "":
		return fmt.Sprintf("check the trigger of its ScaledObject, if there should be work (kubectl describe scaledobjects.keda.sh%s). Do not scale %s up by hand", in(at.Namespace), workload)
	case labels["onpurpose"] != "" && workload != "":
		tool, _, _ := strings.Cut(labels["onpurpose"], " ")
		return fmt.Sprintf("find out why %s scaled %s to 0, and do not scale it up by hand", tool, workload)
	case labels["hint"] != "":
		return compare(res, at, labels["hint"])
	}
	return ""
}

// in is the namespace flag for a command, or "".
func in(ns string) string {
	if !safeRE.MatchString(ns) {
		return ""
	}
	return " -n " + ns
}

// compare names the GitOps object and how to read its last message.
func compare(res *api.InvestigationResult, at model.ResourceRef, hint string) string {
	for _, o := range res.Observations {
		if o.Kind != "gitops.state" || o.Resource != at {
			continue
		}
		kind, ns := "applications.argoproj.io", o.Resource.Namespace
		switch o.Payload["kind"] {
		case "Kustomization":
			kind = "kustomizations.kustomize.toolkit.fluxcd.io"
		case "HelmRelease":
			kind = "helmreleases.helm.toolkit.fluxcd.io"
		}
		if s, _ := o.Payload["app_namespace"].(string); s != "" {
			ns = s
		}
		what := "compare the workload with Git"
		if app, _, failed := strings.Cut(hint, " could not apply "); failed {
			what = "read why " + app + " fails"
		} else if _, app, ok := strings.Cut(hint, " differs from Git, says "); ok {
			app, _, _ = strings.Cut(app, ", ")
			what = "compare the workload with Git, and read the state of " + app
		}
		return read(what, "describe "+kind, model.ResourceRef{Namespace: ns, Name: at.Name})
	}
	return ""
}

// managed names a GitOps app as what it holds, because its own state is no setting.
func managed(at model.ResourceRef) string {
	switch at.Kind {
	case "application", "kustomization", "helmrelease":
		return "what " + at.String() + " manages"
	}
	return at.String()
}

// nodeOf is the node that a pod runs on, or "".
func nodeOf(res *api.InvestigationResult, pod model.ResourceRef) string {
	for _, o := range res.Observations {
		if n, _ := o.Payload["node"].(string); o.Kind == "pod.state" && o.Resource == pod && n != "" {
			return n
		}
	}
	return ""
}

// Package recommend implements the deterministic recommendation rule table:
// the top hypothesis's category maps to a risk-leveled, evidence-linked
// action (Phase 2, read-only). The LLM can paraphrase
// these later; it can never invent actions outside this table.
package recommend

import (
	"fmt"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// ForTop returns recommendations for the top hypothesis. Evidence links are
// attached so every action is traceable to the observations behind it. target is
// the workload that the hypothesis is about, see subject.
func ForTop(h *model.Hypothesis, target model.ResourceRef) []model.Recommendation {
	if h == nil || h.Score == nil {
		return nil
	}
	name := target.String()
	if target.Kind == "namespace" {
		name = "the workload named in the cause"
	}
	table := map[model.HypothesisCategory]rule{
		model.CatMemory: {
			Action: fmt.Sprintf("roll back %s to the last known-good revision", name),
			Risk:   model.RiskMedium,
			Reason: "memory exhaustion after a change - rollback reverts the configuration that grew memory past the limit",
		},
		model.CatConfig: {
			Action: fmt.Sprintf("roll back %s - a commit/change immediately preceded the failure", name),
			Risk:   model.RiskMedium,
			Reason: "configuration regression: the change is temporally correlated with the incident onset",
		},
		model.CatCrashLoop: {
			Action: fmt.Sprintf("inspect %s container logs, then fix or roll back the crashing revision", name),
			Risk:   model.RiskMedium,
			Reason: "application exits repeatedly - logs (already captured in the record) show the exit cause",
		},
		model.CatImage: {
			Action: "verify the image tag exists and registry credentials are valid",
			Risk:   model.RiskLow,
			Reason: "image pull failure - the referenced image/manifest was not found or is unauthorized",
		},
		model.CatScheduling: {
			Action: "read what the scheduler says about the pod: kubectl describe pod",
			Risk:   model.RiskLow,
			Reason: "the pod has no node, so none of its containers can start",
		},
		model.CatNode: {
			Action: "reduce node pressure: evict non-critical workloads, free disk, or add nodes",
			Risk:   model.RiskHigh,
			Reason: "node-level pressure affects every workload on the node - act at the node, not the pod",
		},
		model.CatProbe: {
			Action: "fix the probe (path/port/endpoint) or the application endpoint it checks",
			Risk:   model.RiskLow,
			Reason: "probes fail while the process runs - traffic is withheld or pods are restarted unnecessarily",
		},
		model.CatPVC: {
			Action: "provision a storage class / PV for the claim or reduce the requested size",
			Risk:   model.RiskMedium,
			Reason: "the PersistentVolumeClaim cannot bind - pods stay pending",
		},
		model.CatService: {
			Action: "fix the service selector to match the pods' labels",
			Risk:   model.RiskMedium,
			Reason: "zero ready endpoints while pods run - the selector does not match",
		},
		model.CatHPA: {
			Action: "raise maxReplicas or fix the workload so replicas stay healthy",
			Risk:   model.RiskLow,
			Reason: "the HPA is pinned at its maximum - scale-out cannot compensate",
		},
		model.CatMissingSecret: {
			Action: "create the missing Secret (or key) in the pod's namespace, or fix the reference",
			Risk:   model.RiskLow,
			Reason: "the kubelet cannot start the container without it - the pod recovers on its own once it exists",
		},
		model.CatMissingConfig: {
			Action: "create the missing ConfigMap (or key) in the pod's namespace, or fix the reference",
			Risk:   model.RiskLow,
			Reason: "the kubelet cannot start the container without it - the pod recovers on its own once it exists",
		},
		model.CatInit: {
			Action: "read the init container's logs and fix what it waits for",
			Risk:   model.RiskLow,
			Reason: "the main container starts only after every init container has finished",
		},
		model.CatStorage: {
			Action: "raise the volume or ephemeral-storage limit, or make the application write less",
			Risk:   model.RiskLow,
			Reason: "a new pod fills the same space again",
		},
		model.CatCPU: {
			Action: "raise or remove the CPU limit, then check the probe timeout",
			Risk:   model.RiskLow,
			Reason: "the container is throttled before it can answer the probe - the process itself is healthy",
		},
		model.CatUpstream: {
			Action: "fix the service this workload depends on, not this workload",
			Risk:   model.RiskLow,
			Reason: "the failure starts in the dependency - restarting or rolling back this workload does not help",
		},
		model.CatCreateBlocked: {
			Action: "fix what refuses the pods (quota, LimitRange, policy, webhook or service account), named in the cause",
			Risk:   model.RiskLow,
			Reason: "the API server rejects the pods - the controller creates them on its own once it is allowed to",
		},
		model.CatNodeDown: {
			Action: "check the node: machine, kubelet and network, then bring it back or remove it from the cluster",
			Risk:   model.RiskHigh,
			Reason: "the node stopped reporting - restarting or rolling back the workload does not help",
		},
		model.CatNodeUnusable: {
			Action: "look at what the cause names on this node, then make it usable again or replace it",
			Risk:   model.RiskMedium,
			Reason: "the node takes no new pods, or lets them fail - the workloads on it cannot change that",
		},
		model.CatLoadBalancer: {
			Action: "check the load balancer controller and its events, or install one (MetalLB on bare metal)",
			Risk:   model.RiskLow,
			Reason: "nothing in the cluster has given the service an external address",
		},
		model.CatVolumeAttach: {
			Action: "find the node or pod that still holds the volume, and check the CSI driver",
			Risk:   model.RiskMedium,
			Reason: "the container starts only after its volumes are attached and mounted",
		},
		model.CatNetwork: {
			Action: "check the network plugin (CNI) pods on this node",
			Risk:   model.RiskMedium,
			Reason: "the pod has no network sandbox, so none of its containers can start",
		},
		model.CatNetPolicy: {
			Action: "add a rule to the NetworkPolicy named in the cause that allows this traffic",
			Risk:   model.RiskMedium,
			Reason: "policies that select a pod block everything no rule allows - check with the owner of the policy first",
		},
		model.CatRouting: {
			Action: "fix the route, class or reference named in the cause",
			Risk:   model.RiskMedium,
			Reason: "requests from outside do not reach the service - its pods can be healthy",
		},
		model.CatCertificate: {
			Action: "read the status of the Certificate and its CertificateRequest, then fix the issuer or the DNS record",
			Risk:   model.RiskLow,
			Reason: "clients refuse a connection with an expired or missing certificate",
		},
		model.CatContainerStart: {
			Action: "fix the command, the mount path or the security settings named in the runtime's message",
			Risk:   model.RiskLow,
			Reason: "the runtime cannot start the process - the application code never ran",
		},
		model.CatJob: {
			Action: "read the log of the failed pod, fix the cause, then create the Job again",
			Risk:   model.RiskLow,
			Reason: "a failed Job does not start again on its own",
		},
		model.CatSuspended: {
			Action: "set spec.suspend to false, if it is meant to run",
			Risk:   model.RiskLow,
			Reason: "somebody or a queue controller suspended it - find out who before you change it",
		},
		model.CatReadinessGate: {
			Action: "check the controller that sets this condition, usually the one of the load balancer",
			Risk:   model.RiskLow,
			Reason: "the application is fine - traffic starts as soon as the condition is True",
		},
		model.CatRollout: {
			Action: "if the new version should go out: resume the Deployment, lower the partition, or delete the old pods one by one",
			Risk:   model.RiskMedium,
			Reason: "the update strategy does what it was told to - ask who set it before you change it",
		},
		model.CatDrain: {
			Action: "run one more replica than the budget needs, wait until it is ready, then drain again",
			Risk:   model.RiskLow,
			Reason: "the budget protects the service - deleting it or the pod by hand causes the outage it is there to prevent",
		},
		model.CatAutoscaling: {
			Action: "fix the metric named in the cause: add the resource request, or install the metrics adapter",
			Risk:   model.RiskLow,
			Reason: "without the metric the autoscaler changes nothing, however high the load is",
		},
		model.CatScaledDown: {
			Action: "scale the workload up, if it is meant to run",
			Risk:   model.RiskLow,
			Reason: "somebody or something set it to 0 replicas - find out who before you change it",
		},
		model.CatCustomResource: {
			Action: "read the status of the custom resource named in the cause, and the log of its operator",
			Risk:   model.RiskLow,
			Reason: "the pod recovers on its own once the operator has finished its work",
		},
		model.CatPermission: {
			Action: "add a Role with exactly this verb and resource, and bind it to the ServiceAccount. For the whole cluster it has to be a ClusterRole",
			Risk:   model.RiskMedium,
			Reason: "the API server refuses the call - a wider role than needed is a security problem",
		},
		model.CatGPU: {
			Action: "compare what the application needs with the GPU it gets: memory, driver version and resource limits",
			Risk:   model.RiskLow,
			Reason: "the GPU is outside of the container's memory and CPU limits, so changing those does not help",
		},
		model.CatFailedUpdate: {
			Action: "read the message of the controller, and fix in Git or in the cluster what it names",
			Risk:   model.RiskLow,
			Reason: "the old version stays until an update goes through - Flux and Argo CD try again after a fix",
		},
		model.CatUpdateWaiting: {
			Action: "look at the update it waits for first, not at this one",
			Risk:   model.RiskLow,
			Reason: "it goes on by itself as soon as the other one is ready",
		},
		model.CatTerminating: {
			Action: "find the controller that owns the finalizer or the node that does not answer, and fix that first",
			Risk:   model.RiskMedium,
			Reason: "removing a finalizer by hand skips the cleanup it stands for, and can leave volumes or cloud resources behind",
		},
	}
	r, ok := table[h.Category]
	if p, paused := onPurpose(h); paused {
		r, ok = p, true
	}
	if h.Category == model.CatDrain && overlapRE.MatchString(h.Claim) {
		r = rule{Action: "keep one of the PodDisruptionBudgets for these pods. Delete the others, or change their selectors",
			Risk: model.RiskLow, Reason: "Kubernetes evicts no pod that has more than one budget - more replicas do not help"}
	}
	if h.Action != "" { // a custom rule brings its own
		r, ok = rule{Action: h.Action, Risk: model.RiskMedium, Reason: "from your rule for this cause"}, true
	}
	if !ok {
		return nil
	}
	return []model.Recommendation{{
		ID:       fmt.Sprintf("rec-%s-%s", strings.ToLower(string(h.Category)), target.Name),
		Action:   r.Action,
		Risk:     r.Risk,
		Reason:   r.Reason,
		Evidence: h.Evidence,
	}}
}

// InGit fits the advice to a workload that Flux or Argo CD applies: a change in the
// cluster does not last there. manager is the name of that object, and revision the
// change that broke the workload, or empty when it is not certain. An advice that
// names the thing to change (named) is kept.
func InGit(rec *model.Recommendation, h *model.Hypothesis, target model.ResourceRef, manager, revision string, named bool) {
	if h.Action != "" {
		return
	}
	change := "the change"
	if revision != "" {
		change = "revision " + revision
	}
	const pause = " can undo a rollback in the cluster, so pause its sync first if you need one"
	inGit := fmt.Sprintf(". Change the workload in Git, because %s can undo a change in the cluster", manager)
	if _, held := onPurpose(h); held {
		if neverAdmitted(h) {
			rec.Action += inGit
		}
		return
	}
	switch h.Category {
	case model.CatConfig:
		if named {
			rec.Action += ". " + manager + pause
			return
		}
		rec.Action = fmt.Sprintf("revert %s in Git, from where %s applies it. It%s", change, manager, pause)
	case model.CatMemory:
		if named {
			rec.Action += inGit
			return
		}
		rec.Action = fmt.Sprintf("revert %s in Git, from where %s applies it. It%s", change, manager, pause)
	case model.CatCrashLoop:
		if named {
			rec.Action += fmt.Sprintf(". If the fix is in the workload, change it in Git, because %s can undo a change in the cluster", manager)
			return
		}
		rec.Action = fmt.Sprintf("inspect %s container logs, then fix it or revert %s in Git. %s%s", target, change, manager, pause)
	case model.CatImage, model.CatProbe, model.CatCPU, model.CatStorage, model.CatContainerStart, model.CatScaledDown, model.CatScheduling, model.CatSuspended, model.CatJob:
		rec.Action += inGit
	}
}

// neverAdmitted reports a Job whose own settings can keep it out of its queue.
func neverAdmitted(h *model.Hypothesis) bool {
	return slices.ContainsFunc(h.Evidence, func(id string) bool {
		return strings.HasSuffix(id, ".missing") || strings.HasSuffix(id, ".misconfigured") || strings.HasSuffix(id, ".toobig")
	})
}

// Named puts the workload into the advice for a whole namespace. Many causes say
// "the pod" or "the container", and nothing else tells the reader which one.
func Named(recs []model.Recommendation, h *model.Hypothesis, subject model.ResourceRef) []model.Recommendation {
	if h == nil || h.Score == nil || subject.Kind == "namespace" {
		return recs
	}
	name := subject.String()
	if len(recs) == 0 {
		return []model.Recommendation{{
			ID:       fmt.Sprintf("rec-%s-%s", strings.ToLower(string(h.Category)), subject.Name),
			Action:   "look at " + name,
			Risk:     model.RiskLow,
			Reason:   "the cause is about this workload",
			Evidence: h.Evidence,
		}}
	}
	if !strings.Contains(recs[0].Action, name) {
		recs[0].Action = "for " + name + ": " + recs[0].Action
	}
	return recs
}

// onPurpose replaces the advice when the evidence says that a queue or a
// controller holds the workload back. Starting it by hand is wrong then. So is a
// rollback when no change is known.
func onPurpose(h *model.Hypothesis) (rule, bool) {
	rules := []struct {
		key string
		rule
	}{
		{"deactivated", rule{
			Action: "fix what the cause names, then set spec.active of its Kueue Workload to true. Do not change spec.suspend of the Job",
			Risk:   model.RiskLow,
			Reason: "Kueue does not queue a deactivated Workload again on its own",
		}},
		{"missing", rule{
			Action: "create the queue that the cause names, or name one that exists in the label kueue.x-k8s.io/queue-name of the Job. Do not change spec.suspend of the Job",
			Risk:   model.RiskLow,
			Reason: "Kueue starts the Job on its own once the queue exists",
		}},
		{"misconfigured", rule{
			Action: "correct what the cause names, in the Job or in its queue. Do not change spec.suspend of the Job",
			Risk:   model.RiskLow,
			Reason: "Kueue cannot admit the Job with these settings, however long it waits",
		}},
		{"toobig", rule{
			Action: "lower the request of the Job, or raise the quota of its ClusterQueue. Do not change spec.suspend of the Job",
			Risk:   model.RiskLow,
			Reason: "the Job asks for more than the whole queue can give, so it does not fit even when the queue is empty",
		}},
		{"queue", rule{
			Action: "wait for the queue, or look at its quota and at what is ahead (kubectl get workloads.kueue.x-k8s.io -A). Do not change spec.suspend of the Job",
			Risk:   model.RiskLow,
			Reason: "Kueue starts the Job when the queue admits it - resuming it by hand goes around the queue",
		}},
		{"managedby", rule{
			Action: "ask the controller named in spec.managedBy, and read its log. Do not change spec.suspend of the Job",
			Risk:   model.RiskLow,
			Reason: "that controller decides when the Job runs, and the one built into Kubernetes leaves the Job alone",
		}},
		{"hint", rule{
			Action: "compare the workload with Git in the tool named in the cause, and read its last message",
			Risk:   model.RiskLow,
			Reason: "the two differ, and nothing shows that this came right before the failure",
		}},
		{"controller", rule{
			Action: "look at the controller named in the cause: its status and events say what it waits for. Do not change spec.suspend of the Job",
			Risk:   model.RiskLow,
			Reason: "that controller decides when the Job runs, and it can undo a change made by hand",
		}},
		{"idle", rule{
			Action: "check the trigger of its ScaledObject, if there should be work (kubectl describe scaledobjects.keda.sh -A). Do not scale the workload up by hand",
			Risk:   model.RiskLow,
			Reason: "KEDA owns the number of replicas - it goes back to 0 while no trigger is active",
		}},
		{"onpurpose", rule{
			Action: "find out why the controller named in the cause scaled it to 0, and do not scale it up by hand",
			Risk:   model.RiskLow,
			Reason: "it is at 0 on purpose - scaling it up works against the controller that did it",
		}},
	}
	for _, r := range rules {
		for _, id := range h.Evidence {
			// A Certificate has a key "missing" too, and no queue.
			if r.key == "missing" && h.Category != model.CatSuspended {
				continue
			}
			if strings.HasSuffix(id, "."+r.key) {
				return r.rule, true
			}
		}
	}
	return rule{}, false
}

type rule struct {
	Action string
	Risk   model.Risk
	Reason string
}

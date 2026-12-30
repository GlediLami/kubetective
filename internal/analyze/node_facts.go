package analyze

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// Taint is what is known about a taint by its key.
type Taint struct {
	// By is who sets it, for a sentence.
	By string
	// Problem says what is wrong with the node, or "" when the taint is a normal
	// setting or another fact already shows the problem.
	Problem string
	// Next is what to do about the problem.
	Next string
}

var taints = []struct {
	key *regexp.Regexp
	Taint
}{
	{regexp.MustCompile(`^node\.kubernetes\.io/(not-ready|unreachable|memory-pressure|disk-pressure|pid-pressure|network-unavailable)$`),
		Taint{By: "Kubernetes, because of a condition of the node"}},
	{regexp.MustCompile(`^node\.kubernetes\.io/unschedulable$`), Taint{By: "Kubernetes, because the node is cordoned"}},
	{regexp.MustCompile(`^node\.kubernetes\.io/out-of-service$`),
		Taint{By: "a person", Problem: "somebody marked it as out of service", Next: "find out why the node was taken out of service, then remove the taint or the node"}},
	{regexp.MustCompile(`^node\.cloudprovider\.kubernetes\.io/uninitialized$`),
		Taint{By: "the kubelet", Problem: "the cloud controller has not set it up", Next: "check that the cloud controller manager runs, and read its log"}},
	{regexp.MustCompile(`^node\.cloudprovider\.kubernetes\.io/shutdown$`),
		Taint{By: "the cloud controller", Problem: "the cloud says that its machine is shut down", Next: "start the machine again, or remove the node"}},
	{regexp.MustCompile(`^ToBeDeletedByClusterAutoscaler$`),
		Taint{By: "the cluster autoscaler", Problem: "the cluster autoscaler is removing it", Next: "wait for the autoscaler, or read its log if the node stays"}},
	{regexp.MustCompile(`^karpenter\.sh/(disrupted|disruption)$`),
		Taint{By: "Karpenter", Problem: "Karpenter is removing it", Next: "wait for Karpenter, or read the events of its NodeClaim if the node stays"}},
	{regexp.MustCompile(`^karpenter\.sh/unregistered$`),
		Taint{By: "Karpenter", Problem: "Karpenter has not registered it yet", Next: "read the events of its NodeClaim"}},
	{regexp.MustCompile(`agent-not-ready$`),
		Taint{By: "whoever created the node, for an agent that removes it", Problem: "an agent on it is not ready yet", Next: "check the pod of the agent that the taint names on this node"}},
	{regexp.MustCompile(`^node-role\.kubernetes\.io/(control-plane|master|etcd)$`), Taint{By: "the installer of the cluster, to keep workloads off the control plane"}},
	{regexp.MustCompile(`^DeletionCandidateOfClusterAutoscaler$`), Taint{By: "the cluster autoscaler, which may remove the node later"}},
}

// TaintOf says what a taint means. An unknown one is somebody's own setting.
func TaintOf(key string) Taint {
	for _, t := range taints {
		if t.key.MatchString(key) {
			return t.Taint
		}
	}
	return Taint{By: "somebody in this cluster. Kubernetes does not record who"}
}

// OwnTaints lists the taints of a node.state that are a setting and no problem, and
// that keep pods without a toleration away.
func OwnTaints(o model.Observation) []map[string]any {
	var out []map[string]any
	for _, t := range PayloadMaps(o.Payload, "taints") {
		k := str(t, "taint_key")
		known := TaintOf(k)
		if str(t, "effect") == "PreferNoSchedule" || known.Problem != "" || strings.HasPrefix(k, "node.kubernetes.io/") {
			continue
		}
		out = append(out, t)
	}
	return out
}

var notReady = []struct {
	re  *regexp.Regexp
	why string
}{
	{regexp.MustCompile(`(?i)shutting down`), "it is shutting down"},
	{regexp.MustCompile(`(?i)container runtime is down|container runtime status check may not have completed|failed to get runtime status`), "its container runtime does not answer"},
	{regexp.MustCompile(`(?i)cni|network plugin|NetworkPluginNotReady`), "its network plugin (CNI) is not ready"},
	{regexp.MustCompile(`PLEG is not healthy`), "its kubelet cannot read the state of the containers in time (PLEG)"},
	{regexp.MustCompile(`(?i)CSINode is not yet initialized`), "its registration for volumes (CSINode) is not finished"},
}

// NotReadyWhy reads the reason out of the Ready condition of a node, or returns "".
func NotReadyWhy(o model.Observation) string {
	if str(o.Payload, "status") == "Unknown" {
		return "its kubelet stopped answering"
	}
	for _, n := range notReady {
		if n.re.MatchString(str(o.Payload, "message")) {
			return n.why
		}
	}
	return ""
}

// nodeTrouble are the reasons of events that say what is wrong with a node. Many
// others only tell that a kubelet started.
var nodeTrouble = []string{"SystemOOM", "Rebooted", "EvictionThresholdMet", "ContainerGCFailed", "ImageGCFailed", "FreeDiskSpaceFailed", "KubeletSetupFailed", "NodeAllocatableEnforcementFailed"}

// NodeTrouble reports an event that says what is wrong with its node.
func NodeTrouble(o model.Observation) bool {
	return o.Kind == "event.recorded" && o.Resource.Kind == "node" && contains(nodeTrouble, str(o.Payload, "reason"))
}

// Span is an age for a sentence.
func Span(seconds int64) string {
	d := time.Duration(seconds) * time.Second
	switch {
	case d < 2*time.Minute:
		return fmt.Sprintf("%d seconds", seconds)
	case d < 2*time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

// Moments is an age for something that just began.
func Moments(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < 2*time.Minute:
		return "1 minute"
	}
	return Age(d)
}

// NodeRestarted says when a node went down and came back. The pods show the same when
// only the container runtime did. ready is zero when the node does not say.
func NodeRestarted(node string, at, ready, now time.Time) string {
	s := fmt.Sprintf("%s, or only its container runtime, restarted at %s (%s ago)", node, at.UTC().Format("2006-01-02 15:04 UTC"), Moments(now.Sub(at)))
	if !ready.IsZero() {
		s += ". It is ready again since " + ready.UTC().Format("15:04 UTC")
	}
	return s
}

// Note says something about the target that is no fault, or returns "".
func Note(target model.ResourceRef, obs []model.Observation) string {
	if target.Kind != "node" {
		return AtZero(target, obs)
	}
	var notes []string
	for _, s := range []string{restartNote(target, obs), taintNote(target, obs)} {
		if s != "" {
			notes = append(notes, strings.TrimSuffix(s, "."))
		}
	}
	return strings.Join(notes, ". ")
}

// restartNote says that a node went down and came back, in the words of a scan.
func restartNote(target model.ResourceRef, obs []model.Observation) string {
	for _, o := range obs {
		at, err := time.Parse(time.RFC3339, str(o.Payload, "restarted_at"))
		if o.Kind != "node.state" || o.Resource != target || err != nil {
			continue
		}
		ready, _ := time.Parse(time.RFC3339, str(o.Payload, "restarted_ready_at"))
		n, _ := PayloadInt64(o.Payload, "restarted_pods")
		ago, _ := PayloadInt64(o.Payload, "restarted_seconds")
		return fmt.Sprintf("%s. %d pod(s) on it restarted with it", NodeRestarted("node "+target.Name, at, ready, at.Add(time.Duration(ago)*time.Second)), n)
	}
	return ""
}

func taintNote(target model.ResourceRef, obs []model.Observation) string {
	for _, o := range obs {
		if o.Kind != "node.state" || o.Resource != target {
			continue
		}
		own := OwnTaints(o)
		if len(own) == 0 {
			return ""
		}
		t := own[0]
		more := ""
		if len(own) > 1 {
			more = fmt.Sprintf(" It has %d more like it.", len(own)-1)
		}
		return fmt.Sprintf("%s has the taint %s, so only pods with a toleration for it run there. It is set by %s.%s", target, str(t, "node_taint"), TaintOf(str(t, "taint_key")).By, more)
	}
	return ""
}

// nodeLead is how long before its node a pod can fail because of that node. The kubelet
// needs some minutes to notice a runtime that hangs or a disk that fills up.
const nodeLead = 5 * time.Minute

// Faults that a pod has on every node. Only with one of them its age says something: the
// condition of a node has the time of its last change, and not of its first problem.
const (
	FaultSettings = "settings" // the kubelet could not start it, and said so while the node was fine
	FaultImage    = "image"
	FaultCrash    = "crash"
	FaultLimit    = "limit"
)

// EarlierThanNode reports a pod whose own fault began before its node got a problem, so
// that the node is not its cause.
func EarlierThanNode(began, problem time.Time, fault string) bool {
	if fault == "" || began.IsZero() || problem.IsZero() {
		return false
	}
	if fault == FaultSettings {
		return began.Before(problem)
	}
	return began.Before(problem.Add(-nodeLead))
}

// neverRan reasons depend on the spec of the pod, and not on its node.
var neverRan = []string{"CreateContainerConfigError", "InvalidImageName"}

// NeverRan reports such a reason.
func NeverRan(reason string) bool { return contains(neverRan, reason) }

// FailedBefore names a pod on the node that failed by itself before the node did, when that holds
// for all of its pods here that are not ready.
func FailedBefore(obs []model.Observation, node string, problem time.Time) (pod model.ResourceRef, lead time.Duration, ok bool) {
	for _, o := range obs {
		if o.Kind != "pod.state" || str(o.Payload, "node") != node {
			continue
		}
		at, err := time.Parse(time.RFC3339, str(o.Payload, "unready_since"))
		if err != nil {
			continue
		}
		if !EarlierThanNode(at, problem, str(o.Payload, "own_fault")) {
			return model.ResourceRef{}, 0, false
		}
		if !ok {
			pod, lead, ok = o.Resource, problem.Sub(at), true
		}
	}
	return pod, lead, ok
}

// BeforeNode words it.
func BeforeNode(pod model.ResourceRef, lead time.Duration) string {
	return fmt.Sprintf("%s failed already %s before that, so the node is not the reason", pod, Moments(lead))
}

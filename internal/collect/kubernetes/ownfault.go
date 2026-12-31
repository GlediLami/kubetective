package kubernetes

import (
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/analyze"
)

// UnreadySince is when the pod stopped being ready or never got ready, and zero for one
// that is ready or does not say. With a fault of its own it is when that began, see
// analyze.EarlierThanNode. A pod that is only not ready has no such fault: a node can
// break its pods long before the time that its condition has now.
func UnreadySince(p *corev1.Pod) (at time.Time, fault string) {
	if p.Status.Phase == corev1.PodFailed && analyze.OwnEviction(p.Status.Reason, p.Status.Message) {
		return FailedAt(p), analyze.FaultLimit
	}
	if p.Status.Phase == corev1.PodFailed && !EndedByNode(p) && slices.ContainsFunc(p.Status.ContainerStatuses, func(s corev1.ContainerStatus) bool {
		return s.State.Terminated != nil && endedItself(p, s.Name, s.State.Terminated)
	}) {
		return FailedAt(p), analyze.FaultCrash
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status != corev1.ConditionTrue {
			at = c.LastTransitionTime.Time
		}
	}
	if at.IsZero() {
		return at, ""
	}
	for _, s := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		w := s.State.Waiting
		switch {
		case w == nil:
		case analyze.NeverRan(w.Reason):
			return at, analyze.FaultSettings
		case (w.Reason == "ImagePullBackOff" || w.Reason == "ErrImagePull") && strings.Contains(w.Message, "not found"):
			return at, analyze.FaultImage // the registry answered
		}
	}
	if crash := firstCrash(p, at); !crash.IsZero() {
		return crash, analyze.FaultCrash
	}
	return at, ""
}

// loopRestarts is how many restarts make a loop out of a container that just stopped.
const loopRestarts = 2

// firstCrash is when a crash loop began, and zero without one. Each restart makes the pod
// ready for a moment, so the time of that change is only the one of the last crash. The
// kubelet waits longer before each restart, so their number says how long it takes at least.
func firstCrash(p *corev1.Pod, unready time.Time) (first time.Time) {
	for _, s := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		t, w, r := s.LastTerminationState.Terminated, s.State.Waiting, s.State.Running
		// The node can stop to report between a crash and the next wait. The status then
		// stays at the crash, and the kubelet may have cleaned up the one before.
		stopped := s.State.Terminated
		if stopped != nil && s.RestartCount >= loopRestarts && (t == nil || endedItself(p, s.Name, t)) {
			t = stopped
		}
		if t == nil || !endedItself(p, s.Name, t) {
			continue
		}
		if t != stopped && (w == nil || w.Reason != "CrashLoopBackOff") && (r == nil || unready.Sub(r.StartedAt.Time) >= analyze.StartupGrace*time.Second) {
			continue
		}
		at := t.FinishedAt.Time
		for i, wait := int32(1), 10*time.Second; i < s.RestartCount && wait < backOff(w); i++ {
			at, wait = at.Add(-wait), min(2*wait, 5*time.Minute)
			if at.Before(p.CreationTimestamp.Time) {
				at = p.CreationTimestamp.Time
				break
			}
		}
		// A pod that was never ready did not lose that to its node.
		if unready.Before(at) && unready.Sub(p.CreationTimestamp.Time) <= 2*analyze.StartupGrace*time.Second {
			at = unready
		}
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	return first
}

// endedItself reports a container that nothing outside of it stopped. A SIGKILL or SIGTERM
// comes from a probe or a node, unless it was over its own memory limit.
func endedItself(p *corev1.Pod, name string, t *corev1.ContainerStateTerminated) bool {
	if t.Reason == "OOMKilled" {
		return slices.ContainsFunc(slices.Concat(p.Spec.InitContainers, p.Spec.Containers), func(c corev1.Container) bool {
			return c.Name == name && !c.Resources.Limits.Memory().IsZero()
		})
	}
	return !slices.Contains([]int32{0, 137, 143}, t.ExitCode) && t.Reason != "Unknown" && t.Reason != "ContainerStatusUnknown"
}

var backOffRE = regexp.MustCompile(`^back-off (\S+) restarting`)

// backOff is the wait that the kubelet is at. A short one says that the loop is young, and
// that the other restarts are of another time.
func backOff(w *corev1.ContainerStateWaiting) time.Duration {
	if w != nil {
		if m := backOffRE.FindStringSubmatch(w.Message); m != nil {
			if d, err := time.ParseDuration(m[1]); err == nil && d < 5*time.Minute {
				return d
			}
		}
	}
	return time.Hour // at its longest, or not known
}

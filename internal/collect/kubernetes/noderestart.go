package kubernetes

import (
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
)

const (
	// LostTogether is how close the ends of containers are when their node goes down.
	LostTogether = time.Minute
	// NodeSettles is how long the pods of a node may crash after that, because the
	// network and the DNS of the cluster start at the same time as they do.
	NodeSettles = 5 * time.Minute
)

// LostPod has a container that ended while nobody watched. The container runtime then
// writes exit code 255 with the reason Unknown.
type LostPod struct {
	Name string // with its namespace
	At   time.Time
}

// LostOf finds such a container that ended after start.
func LostOf(p *corev1.Pod, start time.Time) (LostPod, bool) {
	for _, s := range p.Status.ContainerStatuses {
		if t := s.LastTerminationState.Terminated; t != nil && t.Reason == "Unknown" && t.ExitCode == 255 && t.FinishedAt.After(start) {
			return LostPod{p.Namespace + "/" + p.Name, t.FinishedAt.Time}, true
		}
	}
	return LostPod{}, false
}

// NodeRestart says when a node went down and came back, by the pods that ended
// together. One pod is enough when the node says that it was not ready then. ready is
// zero when it does not say. A node that could not be read is nil, and one that is not
// back is no restart.
func NodeRestart(n *corev1.Node, lost []LostPod) (at, ready time.Time, ok bool) {
	if len(lost) == 0 || n != nil && !NodeReady(n) {
		return at, ready, false
	}
	sort.Slice(lost, func(i, j int) bool { return lost[i].At.After(lost[j].At) })
	at = lost[0].At
	together := 0
	for _, p := range lost {
		if lost[0].At.Sub(p.At) <= LostTogether {
			together, at = together+1, p.At
		}
	}
	if n != nil {
		for _, c := range n.Status.Conditions {
			if t := c.LastTransitionTime.Time; c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue && t.After(at.Add(-LostTogether)) && t.Before(at.Add(NodeSettles)) {
				ready = t
			}
		}
	}
	return at, ready, together > 1 || !ready.IsZero()
}

// NodeReady is true too for a node that does not say.
func NodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return true
}

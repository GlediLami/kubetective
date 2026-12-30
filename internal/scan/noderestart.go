package scan

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

const (
	// lostTogether is how close the ends of containers are when their node goes down.
	lostTogether = time.Minute
	// nodeSettles is how long the pods of a node may crash after that, because the
	// network and the DNS of the cluster start at the same time as they do.
	nodeSettles = 5 * time.Minute
)

// lostPod has a container that ended while nobody watched. The container runtime then
// writes exit code 255 with the reason Unknown.
type lostPod struct {
	name string
	at   time.Time
}

func lostOf(p *corev1.Pod, start time.Time) (lostPod, bool) {
	for _, s := range p.Status.ContainerStatuses {
		if t := s.LastTerminationState.Terminated; t != nil && t.Reason == "Unknown" && t.ExitCode == 255 && t.FinishedAt.After(start) {
			return lostPod{p.Namespace + "/" + p.Name, t.FinishedAt.Time}, true
		}
	}
	return lostPod{}, false
}

// nodeRestart is a node whose containers all ended at the same time.
type nodeRestart struct {
	at    time.Time
	ready time.Time // when the node got ready after that, zero when it does not say
	took  []string  // the workloads that are fine again
}

// nodeRestarts finds the nodes that restarted, by the pods that ended together. One
// pod is enough when the node says that it was not ready then.
func nodeRestarts(ctx context.Context, client kubernetes.Interface, lost map[string][]lostPod) (out map[string]*nodeRestart, refused bool) {
	out = map[string]*nodeRestart{}
	for name, pods := range lost {
		sort.Slice(pods, func(i, j int) bool { return pods[i].at.After(pods[j].at) })
		r := &nodeRestart{at: pods[0].at}
		n := 0
		for _, p := range pods {
			if pods[0].at.Sub(p.at) <= lostTogether {
				n, r.at = n+1, p.at
			}
		}
		node, err := client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		refused = refused || apierrors.IsForbidden(err)
		if err == nil {
			if !nodeReady(node) {
				continue // it is not back, and the pods on it say so
			}
			for _, c := range node.Status.Conditions {
				if t := c.LastTransitionTime.Time; c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue && t.After(r.at.Add(-lostTogether)) && t.Before(r.at.Add(nodeSettles)) {
					r.ready = t
				}
			}
		}
		if n > 1 || !r.ready.IsZero() {
			out[name] = r
		}
	}
	return out, refused
}

func nodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return true // it does not say
}

// explains reports whether a container crashed because its node restarted. Too little
// memory has another reason, and so has one that crashes all the time.
func (r *nodeRestart) explains(b *back) bool {
	return r != nil && b.State != analyze.Recurring && b.Reason != "OOMKilled" &&
		!b.end.Before(r.at.Add(-lostTogether)) && !b.end.After(r.at.Add(nodeSettles))
}

func (r *nodeRestart) note(name string, now time.Time) string {
	s := fmt.Sprintf("node %s, or only its container runtime, restarted at %s (%s ago)", name, r.at.UTC().Format("2006-01-02 15:04 UTC"), moments(now.Sub(r.at)))
	if !r.ready.IsZero() {
		s += ". It is ready again since " + r.ready.UTC().Format("15:04 UTC")
	}
	slices.Sort(r.took)
	return s + fmt.Sprintf(". %d workload(s) on it restarted with it and are ready again: %s", len(r.took), some(r.took, maxExamples))
}

// back is a pod with a container that crashed and is ready again.
type back struct {
	analyze.Restart
	node string
	end  time.Time
}

// cameBack finds the container of a pod that is most likely to fail again.
func cameBack(p *corev1.Pod, opt Options) *back {
	var worst *back
	for _, s := range p.Status.ContainerStatuses {
		b := backOf(p, s, opt)
		if b != nil && b.State != analyze.NotBack && (worst == nil || b.State > worst.State) {
			worst = b
		}
	}
	return worst
}

// backOf is nil for a container without a crash that still counts.
func backOf(p *corev1.Pod, s corev1.ContainerStatus, opt Options) *back {
	t := s.LastTerminationState.Terminated
	if t == nil || t.Reason == "Completed" {
		return nil
	}
	n, age := int64(s.RestartCount), opt.Now.Sub(p.CreationTimestamp.Time)
	if !analyze.StillCounts(n, max(0, opt.Now.Sub(t.FinishedAt.Time)), age, opt.Since) {
		return nil
	}
	b := &back{node: p.Spec.NodeName, end: t.FinishedAt.Time}
	b.Restart = analyze.Restart{Pod: model.ResourceRef{Kind: "pod", Namespace: p.Namespace, Name: p.Name}, Container: s.Name, Reason: t.Reason, ExitCode: int64(t.ExitCode), Count: n, Age: age}
	if s.Ready && s.State.Running != nil {
		b.Up = opt.Now.Sub(s.State.Running.StartedAt.Time)
		b.State = analyze.CameBack(n, b.Up, age)
	}
	return b
}

func (b *back) why() string {
	if b.Reason != "" {
		return b.Reason
	}
	return fmt.Sprintf("exit code %d", b.ExitCode)
}

package scan

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
)

// nodeRestart is a node whose containers all ended at the same time.
type nodeRestart struct {
	at    time.Time
	ready time.Time // when the node got ready after that, zero when it does not say
	took  []string  // the workloads that are fine again
}

// nodeRestarts finds the nodes that restarted, by the pods that ended together. One
// pod is enough when the node says that it was not ready then.
func nodeRestarts(ctx context.Context, client kubernetes.Interface, lost map[string][]k8scollect.LostPod) (out map[string]*nodeRestart, refused bool) {
	out = map[string]*nodeRestart{}
	for name, pods := range lost {
		node, err := client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		refused = refused || apierrors.IsForbidden(err)
		if err != nil {
			node = nil
		}
		if at, ready, ok := k8scollect.NodeRestart(node, pods); ok {
			out[name] = &nodeRestart{at: at, ready: ready}
		}
	}
	return out, refused
}

// downNodes knows which nodes are not ready. One that just joined is still starting. It reads a node when a pod asks for it.
type downNodes struct {
	known   map[string]bool
	now     time.Time
	refused bool
}

func (d *downNodes) has(ctx context.Context, client kubernetes.Interface, name string) bool {
	if name == "" {
		return false
	}
	down, ok := d.known[name]
	if !ok {
		n, err := client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		d.refused = d.refused || apierrors.IsForbidden(err)
		down = err == nil && !k8scollect.NodeReady(n) && d.now.Sub(n.CreationTimestamp.Time) > 2*analyze.StartupGrace*time.Second
		d.known[name] = down
	}
	return down
}

// stillTroubled words the nodes that ended pods and are not well yet. The workloads run
// elsewhere, so nothing else in the scan would name the node.
func stillTroubled(ctx context.Context, client kubernetes.Interface, ended map[string][]string) (out []string, refused bool) {
	for _, name := range slices.Sorted(maps.Keys(ended)) {
		node, err := client.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		refused = refused || apierrors.IsForbidden(err)
		if err != nil {
			continue
		}
		var bad []string
		for _, c := range node.Status.Conditions {
			switch {
			case c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue:
				bad = append(bad, "is not ready")
			case strings.HasSuffix(string(c.Type), "Pressure") && c.Status == corev1.ConditionTrue:
				bad = append(bad, "reports "+string(c.Type))
			}
		}
		if len(bad) == 0 {
			continue
		}
		slices.Sort(ended[name])
		w := slices.Compact(ended[name])
		out = append(out, fmt.Sprintf("node %s %s now, and pods of %d workload(s) ended there: %s. Their work is done or goes on without these pods. Next: kubetective investigate node/%s", name, strings.Join(bad, " and "), len(w), some(w, maxExamples), name))
	}
	return out, refused
}

// explains reports whether a container crashed because its node restarted. Too little
// memory has another reason, and so has one that crashes all the time.
func (r *nodeRestart) explains(b *back) bool {
	return r != nil && b.State != analyze.Recurring && b.Reason != "OOMKilled" &&
		!b.end.Before(r.at.Add(-k8scollect.LostTogether)) && !b.end.After(r.at.Add(k8scollect.NodeSettles))
}

func (r *nodeRestart) note(name string, now time.Time) string {
	slices.Sort(r.took)
	return analyze.NodeRestarted("node "+name, r.at, r.ready, now) + fmt.Sprintf(". %d workload(s) on it restarted with it and are ready again: %s. Next: kubetective investigate node/%s", len(r.took), some(r.took, maxExamples), name)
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

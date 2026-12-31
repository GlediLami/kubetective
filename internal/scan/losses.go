package scan

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
)

func (g *group) lose(l analyze.Loss) {
	g.repeats, g.slow = l.Text(g.Target.String(), true), l.Slow
}

func eventsAbout(ctx context.Context, client kubernetes.Interface, opt Options, reason string) ([]corev1.Event, error) {
	list, err := collect.List(ctx, "events/"+opt.Namespace+"/"+reason, func() (*corev1.EventList, error) {
		return client.CoreV1().Events(opt.Namespace).List(ctx, metav1.ListOptions{FieldSelector: "reason=" + reason})
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(list.Items), func(e corev1.Event) bool { return e.Reason != reason }), nil
}

// lostByController finds the StatefulSets and DaemonSets that lose one pod after the
// other. Their controllers delete the failed pods, so it reads events. It returns false
// when these could not be read.
func lostByController(c controllers, groups map[string]*group, nodes pressure, opt Options) bool {
	ctx, client := c.ctx, c.client
	var events []corev1.Event
	owners := map[string]corev1.ObjectReference{}
	for _, reason := range []string{k8scollect.ReasonRecreating, k8scollect.ReasonFailedDaemon} {
		list, err := eventsAbout(ctx, client, opt, reason)
		if err != nil {
			return false
		}
		for _, e := range list {
			o := e.InvolvedObject
			w := model.ResourceRef{Kind: map[string]string{"StatefulSet": "statefulset", "DaemonSet": "daemonset"}[o.Kind], Namespace: o.Namespace, Name: o.Name}
			if groups[w.String()] != nil {
				owners[w.String()] = o
			}
		}
		events = append(events, list...)
	}
	// The controller of a StatefulSet can delete the failed pod without an event of its
	// own (seen with Kubernetes 1.36), so those of the kubelet count too.
	evicted, err := eventsAbout(ctx, client, opt, k8scollect.ReasonEvicted)
	events = append(events, evicted...)
	for k, g := range groups {
		kind := map[string]string{"statefulset": "StatefulSet", "daemonset": "DaemonSet"}[g.Target.Kind]
		if kind == "" {
			continue
		}
		lost := false
		for i := range evicted {
			e := &evicted[i]
			if o := e.InvolvedObject; o.Kind == "Pod" && o.Namespace == g.Target.Namespace && k8scollect.OwnsByName(kind, g.Target.Name, o.Name) {
				lost = true
				nodes.add(g.Target, k8scollect.HostOf(e), e.Message, k8scollect.EventTime(e), opt)
			}
		}
		if lost {
			owners[k] = corev1.ObjectReference{Kind: kind, Namespace: g.Target.Namespace, Name: g.Target.Name}
		}
	}
	for k, o := range owners {
		if l := k8scollect.LostPods(events, o.Kind, o.Namespace, o.Name, versionSince(ctx, client, o), opt.Now); l != nil {
			g := groups[k]
			if c.fate(g.Target, deadPod{}) == over {
				continue
			}
			// A workload that fails now is reported with what its pods say. When that is
			// a node, its own loop is a second cause.
			if own := analyze.EvictedByOwnLimit(l.Message); g.now > 0 {
				if own {
					g.ownLoop = analyze.AlsoLoses(l.N, k, l.Last, l.Message)
					opt.seen.losing(k)
				}
				continue
			}
			opt.seen.losing(k)
			g.lose(l.Loss)
			f := podFact{workload: k, node: l.Node}
			if analyze.OwnEviction(l.Reason, l.Message) {
				f.fault = analyze.FaultLimit
			}
			opt.seen.pod(f, "lost", false)
			g.now, g.PodsTotal, g.pod = l.N, g.PodsTotal+l.N, g.Target
			g.Symptom = "its pods fail, and no event says why"
			if l.Reason != "" {
				g.Symptom = l.Reason
			}
		}
	}
	return err == nil
}

// versionSince is when the current version of a workload was made, or zero when nobody
// can say.
func versionSince(ctx context.Context, client kubernetes.Interface, o corev1.ObjectReference) (at time.Time) {
	list, err := collect.List(ctx, "controllerrevisions/"+o.Namespace, func() (*appsv1.ControllerRevisionList, error) {
		return client.AppsV1().ControllerRevisions(o.Namespace).List(ctx, metav1.ListOptions{})
	})
	if err != nil {
		return at
	}
	newest := int64(-1)
	for _, r := range list.Items {
		if c := metav1.GetControllerOf(&r); c != nil && c.Kind == o.Kind && c.Name == o.Name && r.Revision > newest {
			newest, at = r.Revision, r.CreationTimestamp.Time
		}
	}
	return at
}

// manyEvicted is how many workloads a node has to evict before that is about the node.
const manyEvicted = 3

var nodeShortRE = regexp.MustCompile(`node was low on resource: ([a-z-]+)|node had condition: \[(\w+)`)

// pressure keeps which workloads each node evicted because it ran out of something.
type pressure map[string]*pressed

type pressed struct {
	what   string
	last   time.Time
	from   map[string]bool
	reason string // what the kubelet says about the biggest container
}

func (n pressure) see(w model.ResourceRef, p *corev1.Pod, opt Options) {
	if p.Status.Reason == k8scollect.ReasonEvicted {
		n.add(w, p.Spec.NodeName, p.Status.Message, k8scollect.FailedAt(p), opt)
	}
}

func (n pressure) add(w model.ResourceRef, node, message string, at time.Time, opt Options) {
	m := nodeShortRE.FindStringSubmatch(message)
	if m == nil || node == "" || opt.Now.Sub(at) > opt.Since {
		return
	}
	e := n[node]
	if e == nil {
		e = &pressed{from: map[string]bool{}}
		n[node] = e
	}
	e.from[w.String()] = true
	if at.After(e.last) {
		e.last, e.what = at, m[1]+m[2]
	}
	if quote, big := analyze.BigConsumer(message); big && (e.reason == "" || w.String() < e.reason) {
		e.reason = fmt.Sprintf("%s (%s)", w, quote)
	}
}

// names is what the kubelet says about the biggest container on the node.
func (n pressure) names(node string) string {
	if e := n[node]; e != nil && e.reason != "" {
		return ". The kubelet names " + e.reason
	}
	return ""
}

func (n pressure) notes(now time.Time) map[string]string {
	out := map[string]string{}
	for _, node := range slices.Sorted(maps.Keys(n)) {
		e := n[node]
		if len(e.from) < manyEvicted {
			continue
		}
		s := fmt.Sprintf("node %s evicted pods of %d workloads (%s), the last one %s ago: %s", node, len(e.from), e.what, analyze.Age(now.Sub(e.last)), some(slices.Sorted(maps.Keys(e.from)), maxExamples))
		out[node] = s + n.names(node)
	}
	return out
}

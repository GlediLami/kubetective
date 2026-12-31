package kubernetes

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// The controllers of StatefulSets and DaemonSets delete a failed pod before they make
// the next one. What is left are their events, and those of the kubelet about the pod.
const (
	ReasonRecreating   = "RecreatingFailedPod" // of a StatefulSet
	ReasonFailedDaemon = "FailedDaemonPod"
	ReasonEvicted      = "Evicted"
)

var (
	recreatingRE   = regexp.MustCompile(`failed Pod (\S+)`)
	failedDaemonRE = regexp.MustCompile(`failed daemon pod \S+ on node ([^\s,]+)`)
)

// Lost is a StatefulSet or DaemonSet that loses one pod after the other.
type Lost struct {
	analyze.Loss
	// Reason and Message are those of the kubelet, or empty.
	Reason, Message string
	Node            string // that the last one was on, or empty
}

// LostPods reads that out of events. after is when the current version of the workload
// was made: older failures say nothing about it. The events of a cluster are kept for
// an hour, and a controller stops to write them when there are too many, so the count
// is the least that it can be.
func LostPods(events []corev1.Event, kind, ns, name string, after, now time.Time) *Lost {
	evicted := map[string][]time.Duration{} // by the same
	var last *corev1.Event
	var combined []*corev1.Event
	bySlot := map[string][]time.Duration{} // by pod of a StatefulSet, or by node
	for i := range events {
		e := &events[i]
		o := e.InvolvedObject
		if o.Namespace != ns {
			continue
		}
		slot := ""
		switch {
		case e.Reason == ReasonEvicted && o.Kind == "Pod" && OwnsByName(kind, name, o.Name):
			if slot = o.Name; kind == "DaemonSet" && e.Source.Host != "" {
				slot = e.Source.Host
			}
			evicted[slot] = append(evicted[slot], spread(e, after, now)...)
			if last == nil || EventTime(last).Before(EventTime(e)) {
				last = e
			}
			continue
		case o.Kind != kind || o.Name != name:
			continue
		case e.Reason == ReasonRecreating:
			slot = firstMatch(recreatingRE, e.Message)
		case e.Reason == ReasonFailedDaemon:
			slot = firstMatch(failedDaemonRE, e.Message)
		}
		if slot != "" && strings.HasPrefix(e.Message, "(combined") {
			combined = append(combined, e)
			if _, ok := bySlot[slot]; !ok {
				bySlot[slot] = nil // it names a node too
			}
		} else if slot != "" {
			bySlot[slot] = append(bySlot[slot], spread(e, after, now)...)
		}
	}
	// Many similar events are folded into one that names only the latest node. Its count
	// is about that node when no other event names another one.
	for _, e := range combined {
		ago := spread(e, after, now)
		if len(bySlot) > 1 && len(ago) > 1 {
			ago = ago[:1]
		}
		slot := firstMatch(failedDaemonRE, e.Message) + firstMatch(recreatingRE, e.Message)
		bySlot[slot] = append(bySlot[slot], ago...)
	}
	var fails []analyze.Fail
	for _, ago := range evicted {
		fails = append(fails, inARow(ago)...)
	}
	if l, yes := analyze.KeepsFailing(fails); yes {
		return &Lost{l, ReasonEvicted, last.Message, HostOf(last)}
	}
	// Without the reason, only the same pod or node counts. Three nodes that are shut
	// down are three failed pods too.
	var worst *Lost
	for slot, ago := range bySlot {
		if l, yes := analyze.KeepsFailing(inARow(ago)); yes && (worst == nil || l.N > worst.N) {
			worst = &Lost{Loss: l}
			if kind == "DaemonSet" {
				worst.Node = slot
			}
		}
	}
	return worst
}

// HostOf is the node whose kubelet wrote the event.
func HostOf(e *corev1.Event) string {
	if e.Source.Host != "" {
		return e.Source.Host
	}
	return e.ReportingInstance
}

// inARow are the failures of one pod of a StatefulSet, or of the pods of a DaemonSet on
// one node. There is only one at a time, so each was created after the one before failed.
func inARow(ago []time.Duration) (out []analyze.Fail) {
	slices.Sort(ago)
	for i, d := range ago {
		born := time.Duration(math.MaxInt64) // unknown, so it replaced nothing
		if i+1 < len(ago) {
			born = ago[i+1]
		}
		out = append(out, analyze.Fail{Born: born, Stopped: d, Ago: d})
	}
	return out
}

func firstMatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// OwnsByName tells by its name whose pod it was, because the pod is gone.
func OwnsByName(kind, name, pod string) bool {
	rest, ok := strings.CutPrefix(pod, name+"-")
	if !ok || rest == "" {
		return false
	}
	if kind == "StatefulSet" {
		return strings.Trim(rest, "0123456789") == ""
	}
	return len(rest) == 5 && !strings.Contains(rest, "-")
}

// maxSpread bounds the times that one event stands for.
const maxSpread = 1000

// spread turns an event with a count into that many times between the first and the last.
func spread(e *corev1.Event, after, now time.Time) (ago []time.Duration) {
	n, last := int(e.Count), EventTime(e)
	first := e.FirstTimestamp.Time
	if e.Series != nil {
		n, last = int(e.Series.Count), e.Series.LastObservedTime.Time
		first = e.EventTime.Time
	}
	if first.IsZero() || first.After(last) {
		first = last
	}
	n = min(max(n, 1), maxSpread)
	for i := range n {
		at := last
		if n > 1 {
			at = last.Add(-last.Sub(first) / time.Duration(n-1) * time.Duration(i))
		}
		if !at.Before(after) {
			ago = append(ago, max(now.Sub(at), 0))
		}
	}
	return ago
}

func (c *run) lostPods(ctx context.Context, kind, ns, name string, uid types.UID) *model.Observation {
	res := model.ResourceRef{Kind: strings.ToLower(kind), Namespace: ns, Name: name}
	events := c.events[ns] // read by the caller
	if events.err != nil || !slices.ContainsFunc(events.items, func(e corev1.Event) bool {
		return e.Reason == ReasonRecreating || e.Reason == ReasonFailedDaemon || e.Reason == ReasonEvicted
	}) {
		return nil
	}
	after := time.Time{}
	if cur, _ := c.newestRevisions(ctx, uid, kind, res); cur != nil {
		after = cur.CreationTimestamp.Time
	}
	l := LostPods(events.items, kind, ns, name, after, c.now)
	if l == nil {
		return nil
	}
	o := collect.NewObservation("pods.lost", model.SourceRef{System: "k8s", Query: fmt.Sprintf("list events (pods of %s)", res)}, c.now.Add(-l.Last), res, map[string]any{
		"count": l.N, "span_seconds": int64(l.Span.Seconds()), "last_seconds": int64(l.Last.Seconds()), "slow": l.Slow, "reason": l.Reason, "message": l.Message,
	}, 1.0)
	return &o
}

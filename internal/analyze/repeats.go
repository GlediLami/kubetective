package analyze

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
)

// A workload without a readiness probe counts as ready as soon as its new pod runs,
// also when each pod is evicted seconds later. So failed pods next to ready ones are
// a fault while they keep coming. A loop with one failure in ten minutes or less is
// always seen, whenever somebody looks.
const (
	repeatRounds = 3
	repeatSpan   = 30 * time.Minute
	repeatLast   = 10 * time.Minute
)

// Loss is a workload that loses one pod after the other.
type Loss struct {
	N    int
	Last time.Duration // since the last one
	Span time.Duration // the time that N is about
	// Slow is one that loses a pod now and then, for hours or days. It is up most of
	// the time, so it is a warning.
	Slow bool
}

// Fail is a failed pod. All three are how long ago that was.
type Fail struct {
	Born    time.Duration // it was created
	Stopped time.Duration // its containers ended, so its controller could replace it
	Ago     time.Duration // it was seen as failed, never before Stopped
}

// KeepsFailing takes the failed pods of a workload, and reports whether that goes on. A
// node under pressure evicts all replicas that it has at once, and when the next ones
// work, that is over. So the pods have to be of several rounds: one replaced another
// that had failed before. Two rounds are not enough, because the pods can move to a
// second node that is under pressure too.
func KeepsFailing(fails []Fail) (Loss, bool) {
	if len(fails) == 0 {
		return Loss{}, false
	}
	byAgo := func(a, b Fail) int { return int(a.Ago - b.Ago) }
	l := Loss{Last: max(slices.MinFunc(fails, byAgo).Ago, 0), Span: repeatSpan}
	var lately []Fail
	for _, f := range fails {
		if l.Counts(f.Ago) {
			lately = append(lately, f)
		}
	}
	if l.N = len(lately); rounds(lately) >= repeatRounds && l.Last <= repeatLast {
		return l, true
	}
	// The same rule as for a container that restarts again and again.
	n, first := rounds(fails), slices.MaxFunc(fails, byAgo).Ago
	l = Loss{N: len(fails), Last: l.Last, Span: first, Slow: true}
	return l, often(n, first) && l.Last <= 2*first/time.Duration(n)
}

// rounds is the longest row of pods in which each was created after the one before it
// had failed.
func rounds(fails []Fail) (n int64) {
	sorted := slices.SortedFunc(slices.Values(fails), func(a, b Fail) int { return int(b.Stopped - a.Stopped) })
	var end time.Duration
	for _, f := range sorted {
		if n == 0 || f.Born <= end {
			n, end = n+1, f.Stopped
		}
	}
	return n
}

// Counts reports whether a failure is one of the N.
func (l Loss) Counts(ago time.Duration) bool { return ago <= l.Span }

// likeThis marks a cause that describes the loss of many pods.
const likeThis = " failed like this in the last "

// Text is the sentence behind the cause. ready says that the workload is up now.
func (l Loss) Text(workload string, ready bool) string {
	when := "less than a minute"
	if l.Last >= time.Minute {
		when = Age(l.Last)
	}
	s := fmt.Sprintf("%d pods of %s%s%s, the last one %s ago", l.N, workload, likeThis, Age(l.Span), when)
	if ready {
		s += ". All replicas are ready for now, and the next pod can fail the same way"
	}
	return s
}

// CurrentRevision keeps the failures of a version that still runs. After a rollout those
// of the version before say nothing any more.
func CurrentRevision(revision string, running []string) bool {
	return revision == "" || len(running) == 0 || slices.Contains(running, revision)
}

// Try is a failed pod of a Job.
type Try struct{ Ago, Ran time.Duration }

// Tries are the pods of a Job that has tries left.
type Tries struct {
	Failed    []Try
	Succeeded []time.Duration // how long ago
	Running   []time.Duration // for how long
	// Count and Worked are from the status of the Job, which also knows the pods that
	// are gone.
	Count, Worked int64
}

const (
	vainTries = 3
	vainAfter = 10 * time.Minute
)

// InVain reports a Job that tries again and gets nowhere. The limit of tries can be 100,
// and the pause between two tries grows to six minutes, so waiting for the end of the
// Job can take a day. A Job is given up after three failures without a success, or ten
// minutes after the first failure. One that had a success needs both, counted from the
// last success, because single pods of a big Job may fail.
//
// A try that runs for more than ten minutes and longer than each failed one is past the
// point where the others failed.
func (t Tries) InVain() bool {
	since := t.since()
	n, first, longest := int64(len(since)), time.Duration(0), time.Duration(0)
	for _, f := range since {
		first, longest = max(first, f.Ago), max(longest, f.Ran)
	}
	for _, d := range t.Running {
		if d >= vainAfter && d > longest {
			return false
		}
	}
	if t.Worked > 0 || len(t.Succeeded) > 0 {
		return n >= vainTries && first >= vainAfter
	}
	return max(n, t.Count) >= vainTries || first >= vainAfter
}

// since are the failures after the last success.
func (t Tries) since() []Try {
	if len(t.Succeeded) == 0 {
		return t.Failed
	}
	last := slices.Min(t.Succeeded)
	return slices.DeleteFunc(slices.Clone(t.Failed), func(f Try) bool { return f.Ago > last })
}

// "Container app was using 14Gi, request is 0, has larger consumption of memory."
var (
	consumerRE  = regexp.MustCompile(`[Cc]ontainer \S+ was using (\S+), request is (\S+), has larger consumption of [a-z-]+`)
	thresholdRE = regexp.MustCompile(`Threshold quantity: ([^\s,]+),`)
)

// BigConsumer is what the kubelet says about a container that used more than it asked
// for, when the node ran out of something. The kubelet writes that about small ones too.
// big is set for one that took more than the node has to keep free, on top of its request.
func BigConsumer(message string) (quote string, big bool) {
	keep := thresholdRE.FindStringSubmatch(message)
	for _, m := range consumerRE.FindAllStringSubmatch(message, -1) {
		if quote == "" {
			quote = m[0]
		}
		if keep == nil {
			continue
		}
		used, err1 := resource.ParseQuantity(m[1])
		asked, err2 := resource.ParseQuantity(m[2])
		free, err3 := resource.ParseQuantity(keep[1])
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		if used.Sub(asked); used.Cmp(free) >= 0 {
			return m[0], true
		}
	}
	return quote, false
}

// Repeats reports a cause that is about a workload that loses one pod after the other.
func Repeats(claim string) bool { return strings.Contains(claim, likeThis) }

// UsedTooMuch follows the claim about an eviction by the node that the pod itself caused.
const UsedTooMuch = ", which used much more than it asked for"

// BlamesConsumer reports such a claim.
func BlamesConsumer(claim string) bool { return strings.Contains(claim, UsedTooMuch) }

// OwnEviction reports an eviction that the pod caused itself: it went over its own limit,
// or the kubelet names it as the one that filled the node.
func OwnEviction(reason, message string) bool {
	_, big := BigConsumer(message)
	return reason == "Evicted" && (big || EvictedByOwnLimit(message))
}

var ownLimitRE = regexp.MustCompile(`(?i)^(usage of emptydir volume .* exceeds the limit|pod ephemeral local storage usage exceeds|container .+ exceeded its local ephemeral storage limit)`)

// EvictedByOwnLimit reports the text of an eviction because of a limit of the pod. The
// node has nothing to do with it.
func EvictedByOwnLimit(message string) bool { return ownLimitRE.MatchString(message) }

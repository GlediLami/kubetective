package analyze

import (
	"fmt"
	"regexp"
	"slices"
	"time"
)

// A workload without a readiness probe counts as ready as soon as its new pod runs,
// also when each pod is evicted seconds later. So failed pods next to ready ones are
// a fault while they keep coming. A loop with one failure in ten minutes or less is
// always seen, whenever somebody looks.
const (
	repeatCount = 3
	repeatSpan  = 30 * time.Minute
	repeatLast  = 10 * time.Minute
)

// KeepsFailing takes how long ago each pod of a workload failed for a reason of its
// own, and reports whether that goes on. n is how many count.
func KeepsFailing(ago []time.Duration) (n int, last time.Duration, yes bool) {
	last = repeatSpan
	for _, d := range ago {
		if FailedLately(d) {
			n, last = n+1, min(last, max(d, 0))
		}
	}
	return n, last, n >= repeatCount && last <= repeatLast
}

// FailedLately reports a failure that counts for KeepsFailing.
func FailedLately(ago time.Duration) bool { return ago <= repeatSpan }

// KeepsFailingText is the sentence behind the cause.
func KeepsFailingText(workload string, n int, last time.Duration) string {
	when := "less than a minute"
	if last >= time.Minute {
		when = Age(last)
	}
	return fmt.Sprintf("%d pods of %s failed like this in the last %d minutes, the last one %s ago. All replicas are ready for now, and the next pod can fail the same way", n, workload, int(repeatSpan.Minutes()), when)
}

var (
	// "Usage of EmptyDir volume "tmp" exceeds the limit "10Mi".", "Container app
	// exceeded its local ephemeral storage limit "1Gi"." and "Pod ephemeral local
	// storage usage exceeds the total limit of containers 10Mi.".
	ownLimitRE = regexp.MustCompile(`(?i)usage of emptydir volume .* exceeds the limit|ephemeral (?:local )?storage .*limit`)
	nodesRE    = regexp.MustCompile(`(?i)node was low on resource|node had condition`)
)

// EvictedByOwnLimit reports an eviction that the pod caused itself. Pressure on the
// node is the story of the node.
func EvictedByOwnLimit(reason, message string) bool {
	return reason == "Evicted" && ownLimitRE.MatchString(message) && !nodesRE.MatchString(message)
}

// CurrentRevision keeps the failures of a version that still runs. After a rollout those
// of the version before say nothing any more.
func CurrentRevision(revision string, running []string) bool {
	return revision == "" || len(running) == 0 || slices.Contains(running, revision)
}

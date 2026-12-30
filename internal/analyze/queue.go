package analyze

import (
	"regexp"
	"strings"
)

// queueGone is what Kueue says about a LocalQueue or ClusterQueue that is not
// there. The texts are those of the versions 0.8 to 0.21.
var queueGone = regexp.MustCompile(`^(LocalQueue|ClusterQueue) \S+ (doesn't exist|not found|is terminating or missing)$`)

// NeverAdmitted says why a queue can never admit a Job as things are, or "" when
// waiting can help: "missing" is a queue that does not exist, "misconfigured"
// another setting, "toobig" a request above the maximum of the queue. The
// arguments are the queue_state, queue_reason and queue_message of a job.state.
//
// Kueue has a reason for each since 0.19, and sets it by default since 0.20. In
// older versions only the message tells.
// https://github.com/kubernetes-sigs/kueue/blob/v0.21.2/apis/kueue/v1beta2/workload_types.go
func NeverAdmitted(state, reason, message string) string {
	switch {
	case state != "waiting":
		return ""
	case queueGone.MatchString(message):
		return "missing"
	case reason == "Misconfigured", message == "Workload namespace doesn't match ClusterQueue selector":
		return "misconfigured"
	case reason == "ExceedsMaxQuota":
		return "toobig"
	// The message lists every flavor that was tried. One that is only full now
	// can admit the Job later.
	case strings.Contains(message, "insufficient quota for ") && !strings.Contains(message, "insufficient unused quota"):
		return "toobig"
	}
	return ""
}

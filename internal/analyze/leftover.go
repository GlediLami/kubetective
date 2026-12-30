package analyze

import (
	"fmt"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// WithoutLeftovers takes out the facts about pods in phase Failed that are no fault
// now: their Job is done or tries again, or their workload has all replicas ready.
// A workload that loses one pod after the other keeps its latest ones, see
// KeepsFailing, and again has a sentence about it for each of them.
// note says so for the first of the others. A pod that is itself the target stays in.
func WithoutLeftovers(target model.ResourceRef, obs []model.Observation) (kept []model.Observation, note string, again map[string]string) {
	parent := map[string]string{} // ReplicaSet to its Deployment
	state := map[string]string{}
	running := map[string][]string{} // revisions of the pods that did not fail
	key := func(kind, ns string, name any) string {
		return strings.ToLower(kind) + "/" + ns + "/" + fmt.Sprint(name)
	}
	for _, o := range obs {
		me := key(o.Resource.Kind, o.Resource.Namespace, o.Resource.Name)
		switch {
		case o.Kind == "resource.owner" && strings.EqualFold(o.Resource.Kind, "replicaset"):
			parent[me] = key(str(o.Payload, "owner_kind"), o.Resource.Namespace, o.Payload["owner_name"])
		case o.Kind == "job.state" && o.Payload["complete"] == true:
			state[me] = "and the Job finished its work"
		case o.Kind == "job.state" && o.Payload["trying"] == true:
			state[me] = "and the Job still has tries left. It is " + tooEarly
		case (o.Kind == "deployment.state" || o.Kind == "workload.state") && o.Payload["all_ready"] == true:
			state[me] = allReady
		}
	}
	workload := func(o model.Observation) string {
		up := key(str(o.Payload, "owner_kind"), o.Resource.Namespace, o.Payload["owner_name"])
		if p := parent[up]; p != "" {
			return p
		}
		return up
	}
	for _, o := range obs {
		if h := str(o.Payload, "revision_hash"); o.Kind == "pod.state" && str(o.Payload, "phase") != "Failed" && h != "" {
			running[workload(o)] = append(running[workload(o)], h)
		}
	}
	lately := map[string][]string{} // pods that failed by themselves, by workload
	ago := map[string][]time.Duration{}
	for _, o := range obs {
		s, timed := PayloadInt64(o.Payload, "failed_seconds")
		d, up := time.Duration(s)*time.Second, workload(o)
		if o.Kind != "pod.state" || !timed || o.Payload["own_failure"] != true || state[up] != allReady || !FailedLately(d) || !CurrentRevision(str(o.Payload, "revision_hash"), running[up]) {
			continue
		}
		lately[up], ago[up] = append(lately[up], o.Resource.String()), append(ago[up], d)
	}
	again = map[string]string{}
	for up, pods := range lately {
		if n, last, yes := KeepsFailing(ago[up]); yes {
			for _, p := range pods {
				again[p] = KeepsFailingText(up, n, last)
			}
		}
	}
	type owned struct{ name, why, reason string }
	gone := map[string]bool{}
	var first owned
	for _, o := range obs {
		if o.Kind != "pod.state" || str(o.Payload, "phase") != "Failed" || o.Resource == target {
			continue
		}
		up := workload(o)
		if state[up] == "" || again[o.Resource.String()] != "" {
			continue
		}
		if len(gone) == 0 {
			first = owned{up, state[up], str(o.Payload, "reason")}
		}
		gone[o.Resource.String()] = true
	}
	if len(gone) == 0 {
		return obs, "", again
	}
	for _, o := range obs {
		if !gone[o.Resource.String()] {
			kept = append(kept, o)
		}
	}
	if first.reason != "" {
		first.reason = " (" + first.reason + ")"
	}
	return kept, fmt.Sprintf("%d pod(s) failed%s, such as one of %s, %s", len(gone), first.reason, first.name, first.why), again
}

const (
	tooEarly = "too early to say whether it works"
	allReady = "and all replicas are ready without it"
)

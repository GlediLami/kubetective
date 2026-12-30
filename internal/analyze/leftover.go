package analyze

import (
	"fmt"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// WithoutLeftovers takes out the facts about pods in phase Failed that are no fault
// now: their Job is done or tries again, or their workload has all replicas ready.
// note says so for the first of them. A pod that is itself the target stays in.
func WithoutLeftovers(target model.ResourceRef, obs []model.Observation) (kept []model.Observation, note string) {
	parent := map[string]string{} // ReplicaSet to its Deployment
	state := map[string]string{}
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
			state[me] = "and all replicas are ready without it"
		}
	}
	type owned struct{ name, why, reason string }
	gone := map[string]bool{}
	var first owned
	for _, o := range obs {
		if o.Kind != "pod.state" || str(o.Payload, "phase") != "Failed" || o.Resource == target {
			continue
		}
		up := key(str(o.Payload, "owner_kind"), o.Resource.Namespace, o.Payload["owner_name"])
		if p := parent[up]; p != "" {
			up = p
		}
		if state[up] == "" {
			continue
		}
		if len(gone) == 0 {
			first = owned{up, state[up], str(o.Payload, "reason")}
		}
		gone[o.Resource.String()] = true
	}
	if len(gone) == 0 {
		return obs, ""
	}
	for _, o := range obs {
		if !gone[o.Resource.String()] {
			kept = append(kept, o)
		}
	}
	if first.reason != "" {
		first.reason = " (" + first.reason + ")"
	}
	return kept, fmt.Sprintf("%d pod(s) failed%s, such as one of %s, %s", len(gone), first.reason, first.name, first.why)
}

const tooEarly = "too early to say whether it works"

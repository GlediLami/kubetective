package analyze

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// Again is what to say about a pod that failed like others before it.
type Again struct {
	Text string
	Slow bool // it happens now and then, so it is a warning
}

func failedAgo(o model.Observation) (time.Duration, bool) {
	s, ok := PayloadInt64(o.Payload, "failed_seconds")
	return time.Duration(s) * time.Second, ok && o.Kind == "pod.state" && str(o.Payload, "phase") == "Failed"
}

// LostPods reads a pods.lost fact. The controllers of StatefulSets and DaemonSets delete
// a failed pod, so only events tell about it.
func LostPods(o model.Observation) (Loss, bool) {
	n, _ := PayloadInt64(o.Payload, "count")
	span, _ := PayloadInt64(o.Payload, "span_seconds")
	last, _ := PayloadInt64(o.Payload, "last_seconds")
	return Loss{N: int(n), Span: time.Duration(span) * time.Second, Last: time.Duration(last) * time.Second, Slow: o.Payload["slow"] == true}, o.Kind == "pods.lost"
}

// jobTries reads what became of the pods of each Job that has tries left. The fact about
// a Job that tries in vain loses its mark, so the rules see a Job that fails.
func jobTries(obs []model.Observation) ([]model.Observation, map[string]Tries) {
	tries := map[string]Tries{}
	of := func(o model.Observation) string {
		return "job/" + o.Resource.Namespace + "/" + str(o.Payload, "owner_name")
	}
	for _, o := range obs {
		if o.Kind != "pod.state" || str(o.Payload, "owner_kind") != "Job" {
			continue
		}
		t := tries[of(o)]
		age, _ := PayloadInt64(o.Payload, "age_seconds")
		ran := time.Duration(age) * time.Second
		if ago, ok := failedAgo(o); ok {
			t.Failed = append(t.Failed, Try{ago, ran - ago})
		} else if s, ok := PayloadInt64(o.Payload, "succeeded_seconds"); ok {
			t.Succeeded = append(t.Succeeded, time.Duration(s)*time.Second)
		} else if str(o.Payload, "phase") == "Running" {
			t.Running = append(t.Running, ran)
		}
		tries[of(o)] = t
	}
	out := obs
	for i, o := range obs {
		if o.Kind != "job.state" || o.Payload["trying"] != true {
			continue
		}
		t := tries[o.Resource.String()]
		t.Count, _ = PayloadInt64(o.Payload, "failed")
		t.Worked, _ = PayloadInt64(o.Payload, "succeeded")
		tries[o.Resource.String()] = t
		if t.InVain() {
			if &out[0] == &obs[0] {
				out = slices.Clone(obs)
			}
			out[i].Payload = maps.Clone(o.Payload)
			delete(out[i].Payload, "trying")
			out[i].Payload["in_vain"] = true
		}
	}
	return out, tries
}

// WithoutLeftovers takes out the facts about pods in phase Failed that are no fault
// now: their Job is done or tries again, or their workload has all replicas ready
// or wants none.
// A Job that tries again in vain is no Job that is still at work, see Tries.
// A workload that loses one pod after the other keeps its latest ones, see
// KeepsFailing, and again says so for each of them.
// note says so for the first of the others. A pod that is itself the target stays in.
func WithoutLeftovers(target model.ResourceRef, obs []model.Observation) (kept []model.Observation, note string, again map[string]Again) {
	obs, tries := jobTries(obs)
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
		case o.Kind == "job.state" && o.Payload["trying"] == true && !tries[me].InVain():
			state[me] = "and the Job still has tries left. It is " + tooEarly
		case o.Kind == "job.state" && o.Payload["none_wanted"] == true:
			state[me] = "and the Job is suspended, so it makes no other one"
		case (o.Kind == "deployment.state" || o.Kind == "workload.state") && o.Payload["none_wanted"] == true:
			state[me] = noneWanted
		case (o.Kind == "deployment.state" || o.Kind == "workload.state") && o.Payload["all_ready"] == true:
			state[me] = allReady
		}
	}
	// Only events tell about these pods, and there is no next one.
	obs = slices.DeleteFunc(slices.Clone(obs), func(o model.Observation) bool {
		return o.Kind == "pods.lost" && state[o.Resource.String()] == noneWanted
	})
	workload := func(o model.Observation) string {
		up := key(str(o.Payload, "owner_kind"), o.Resource.Namespace, o.Payload["owner_name"])
		if p := parent[up]; p != "" {
			return p
		}
		return up
	}
	for _, o := range obs {
		if h := str(o.Payload, "revision_hash"); o.Kind == "pod.state" && !isOver(o) && h != "" {
			running[workload(o)] = append(running[workload(o)], h)
		}
	}
	lost := map[string][]model.Observation{} // failed pods that can be part of a loop, by workload
	for _, o := range obs {
		if _, timed := failedAgo(o); timed && o.Payload["can_repeat"] == true && state[workload(o)] == allReady && CurrentRevision(str(o.Payload, "revision_hash"), running[workload(o)]) {
			lost[workload(o)] = append(lost[workload(o)], o)
		}
	}
	again = map[string]Again{}
	for up, pods := range lost {
		var fails []Fail
		for _, o := range pods {
			ago, _ := failedAgo(o)
			born, _ := PayloadInt64(o.Payload, "created_seconds")
			stopped, _ := PayloadInt64(o.Payload, "stopped_seconds")
			fails = append(fails, Fail{Born: time.Duration(born) * time.Second, Stopped: time.Duration(stopped) * time.Second, Ago: ago})
		}
		l, yes := KeepsFailing(fails)
		for i, o := range pods {
			if yes && l.Counts(fails[i].Ago) {
				again[o.Resource.String()] = Again{l.Text(up, true), l.Slow}
			}
		}
	}
	for _, o := range obs {
		if l, ok := LostPods(o); ok {
			again[o.Resource.String()] = Again{l.Text(o.Resource.String(), state[o.Resource.String()] == allReady), l.Slow}
		}
	}
	type owned struct{ name, why, reason string }
	gone := map[string]bool{}
	var first owned
	what := "failed"
	for _, o := range obs {
		if !isOver(o) || o.Resource == target {
			continue
		}
		up := workload(o)
		if state[up] == "" || again[o.Resource.String()].Text != "" {
			continue
		}
		if len(gone) == 0 {
			first = owned{up, state[up], str(o.Payload, "reason")}
		}
		if str(o.Payload, "phase") != "Failed" || str(o.Payload, "api_phase") != "" {
			what = "ended"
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
	return kept, fmt.Sprintf("%d pod(s) %s%s, such as one of %s, %s", len(gone), what, first.reason, first.name, first.why), again
}

// isOver reports a pod that does no work any more and whose controller makes another one.
// For a Job, the phase Succeeded is the work done.
func isOver(o model.Observation) bool {
	if o.Kind != "pod.state" {
		return false
	}
	switch str(o.Payload, "phase") {
	case "Failed":
		return true
	case "Succeeded":
		k := str(o.Payload, "owner_kind")
		return k != "" && k != "Job"
	}
	return false
}

const (
	tooEarly   = "too early to say whether it works"
	noneWanted = "and it is scaled to 0, so no other one takes its place"
	allReady   = "and all replicas are ready without it"
)

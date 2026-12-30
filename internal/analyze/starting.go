package analyze

import (
	"fmt"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// StatusStarting is a target that is on its way up and has time left.
const StatusStarting = "STARTING"

// Starting is a pod that is not ready and is not late either.
type Starting struct {
	Pod  model.ResourceRef
	Why  string // what gives it the time
	Left int64  // seconds
}

// containerOf keeps the containers of different pods apart.
type containerOf struct{ pod, name string }

// Startups finds the pods that are still within the time that their own spec gives them:
// the startup probe, the delay before the first readiness probe, or the progress deadline
// of their rollout. One more fault, such as a crash or a dead dependency, ends that.
func Startups(obs []model.Observation) map[string]Starting {
	obs = present(obs)
	faulty := map[string]bool{}
	for key := range ProbeKills(obs) {
		faulty[key] = true
	}
	for key := range DeadDependencies(obs) {
		faulty[key] = true
	}
	for key := range WrongPorts(obs) {
		faulty[key] = true
	}
	for key := range BlockedDependencies(obs) {
		faulty[key] = true
	}
	allowed := map[containerOf]Starting{}
	for _, o := range obs {
		for _, p := range PayloadMaps(o.Payload, "probes") {
			at := containerOf{o.Resource.String(), str(o.Payload, "container")}
			budget, _ := PayloadInt64(p, "budget_seconds")
			delay, _ := PayloadInt64(p, "delay_seconds")
			switch {
			case str(p, "type") == "startup" && budget > 0:
				allowed[at] = Starting{Why: "startup probe", Left: budget}
			case str(p, "type") == "readiness" && delay > 0 && allowed[at].Why == "":
				allowed[at] = Starting{Why: "readiness probe", Left: delay}
			}
		}
	}
	out, plain := map[string]Starting{}, map[string]bool{}
	for _, o := range obs {
		key := o.Resource.String()
		if o.Resource.Kind != "pod" || faulty[key] {
			continue
		}
		restarts, _ := PayloadInt64(o.Payload, "restarts")
		switch o.Kind {
		case "pod.state":
			phase := str(o.Payload, "phase")
			faulty[key] = restarts > 0 || str(o.Payload, "node") == "" || phase != "Running" && phase != "Pending" || len(ClosedGates(o)) > 0
		case "container.terminated":
			faulty[key] = o.Payload["previous"] == true || str(o.Payload, "reason") != "Completed"
		case "container.waiting":
			r := str(o.Payload, "reason")
			faulty[key] = r != "" && r != "Pending" && r != "ContainerCreating" && r != "PodInitializing"
			plain[key] = true
		case "container.running":
			if o.Payload["init"] == true {
				if o.Payload["sidecar"] != true {
					faulty[key] = true // it has rules of its own
				}
				continue
			}
			if ready, known := o.Payload["ready"].(bool); ready || !known {
				continue
			}
			up, timed := PayloadInt64(o.Payload, "running_seconds")
			s, ok := allowed[containerOf{key, str(o.Payload, "container")}]
			if s.Left -= up; !ok || !timed || s.Left <= 0 {
				plain[key] = true
				continue
			}
			s.Pod = o.Resource
			if have, seen := out[key]; !seen || s.Left < have.Left {
				out[key] = s
			}
		}
	}
	// Without a time of its own, a pod has the time of its rollout.
	for _, o := range obs {
		key := o.Resource.String()
		if o.Kind != "pod.state" || !plain[key] || faulty[key] {
			continue
		}
		delete(out, key)
		age, _ := PayloadInt64(o.Payload, "age_seconds")
		if left := rolloutLeft(obs, o.Resource, age); left > 0 && !warned(obs, o.Resource, age) {
			out[key] = Starting{Pod: o.Resource, Why: "rollout", Left: left}
		}
	}
	for key := range faulty {
		if faulty[key] {
			delete(out, key)
		}
	}
	return out
}

// rolloutLeft is what is left of the progress deadline of the Deployment of a pod.
func rolloutLeft(obs []model.Observation, pod model.ResourceRef, age int64) int64 {
	for _, o := range obs {
		left, ok := PayloadInt64(o.Payload, "progress_left_seconds")
		limit, _ := PayloadInt64(o.Payload, "progress_deadline_seconds")
		if ok && o.Kind == "deployment.state" && o.Resource.Namespace == pod.Namespace && strings.HasPrefix(pod.Name, o.Resource.Name+"-") && age < limit {
			return left
		}
	}
	return 0
}

// warned reports a warning about a pod. A readiness probe that fails at first is none.
func warned(obs []model.Observation, pod model.ResourceRef, age int64) bool {
	for _, o := range obs {
		if o.Kind != "event.recorded" || o.Resource != pod || str(o.Payload, "type") == "Normal" {
			continue
		}
		if age >= StartupGrace || !strings.HasPrefix(str(o.Payload, "message"), "Readiness probe") {
			return true
		}
	}
	return false
}

// onlyStarting reports a Service whose addresses all belong to pods that still start.
func onlyStarting(o model.Observation, starting map[string]Starting) bool {
	total, _ := PayloadInt64(o.Payload, "total_endpoints")
	n := int64(0)
	for _, s := range starting {
		if s.Pod.Namespace == o.Resource.Namespace {
			n++
		}
	}
	return total > 0 && n >= total
}

// WaitsForStart reports a Service without ready addresses, only because its pods start.
func WaitsForStart(o model.Observation, obs []model.Observation) bool {
	return onlyStarting(o, Startups(obs))
}

// StartNote says which pod still starts, how long it may take, and who serves until then.
func StartNote(obs []model.Observation) string {
	starting := Startups(obs)
	var first *Starting
	for _, o := range obs {
		if s, ok := starting[o.Resource.String()]; ok && o.Kind == "pod.state" {
			first = &s
			break
		}
	}
	if first == nil {
		return ""
	}
	limit := map[string]string{"startup probe": "Its startup probe gives it", "readiness probe": "Its first readiness probe comes in", "rollout": "The progress deadline of its rollout is in"}[first.Why]
	left := seconds(first.Left)
	if first.Why == "startup probe" {
		left += " more"
	}
	note := fmt.Sprintf("%s is still starting, and that is not a fault yet. %s %s", first.Pod, limit, left)
	if n := len(starting) - 1; n > 0 {
		note += fmt.Sprintf(". %d more pod(s) are starting too", n)
	}
	for _, o := range obs {
		if o.Kind != "deployment.state" || o.Resource.Namespace != first.Pod.Namespace || !strings.HasPrefix(first.Pod.Name, o.Resource.Name+"-") {
			continue
		}
		have, _ := PayloadInt64(o.Payload, "replicas")
		updated, _ := PayloadInt64(o.Payload, "updated_replicas")
		ready, _ := PayloadInt64(o.Payload, "available_replicas")
		switch {
		case ready > 0 && have > updated && int64(len(starting)) >= updated:
			note += fmt.Sprintf(". Until then %d pod(s) of the old version serve", ready)
		case ready > 0:
			note += fmt.Sprintf(". Until then %d other pod(s) serve", ready)
		}
		break
	}
	return note
}

func seconds(n int64) string {
	if n < 120 {
		return fmt.Sprintf("%d seconds", n)
	}
	return Age(time.Duration(n) * time.Second)
}

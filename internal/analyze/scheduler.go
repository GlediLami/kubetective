package analyze

import (
	"fmt"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// Unseen is a pod that no scheduler has looked at.
type Unseen struct {
	Scheduler string
	Waiting   time.Duration
	Own       bool   // not the scheduler that comes with Kubernetes
	Gone      bool   // the control plane is in the cluster, and its scheduler is not
	Pod       string // the scheduler pod that is not ready, when no other one is
	Reason    string
	Runs      bool
}

// UnseenPod reads that fact. A message of a scheduler proves the opposite.
func UnseenPod(obs []model.Observation, pod model.ResourceRef) (Unseen, bool) {
	var u Unseen
	found := false
	for _, o := range obs {
		if o.Resource != pod {
			continue
		}
		if r := str(o.Payload, "reason"); o.Kind == "event.recorded" && (r == "FailedScheduling" || r == "NotTriggerScaleUp" || r == "Scheduled") {
			return Unseen{}, false
		}
		if o.Kind != "scheduling.none" {
			continue
		}
		n, _ := PayloadInt64(o.Payload, "waiting_seconds")
		total, counted := PayloadInt64(o.Payload, "total")
		ready, _ := PayloadInt64(o.Payload, "ready")
		u, found = Unseen{Scheduler: str(o.Payload, "scheduler"), Waiting: time.Duration(n) * time.Second}, true
		u.Own = u.Scheduler != "default-scheduler"
		u.Gone = counted && total == 0 && o.Payload["control_plane"] == true
		u.Runs = ready > 0
		if total > 0 && ready == 0 {
			u.Pod, u.Reason = str(o.Payload, "failing_pod"), str(o.Payload, "failing_reason")
		}
	}
	return u, found
}

// Claim says it in words.
func (u Unseen) Claim() string {
	s := fmt.Sprintf("No scheduler has looked at the pod. It asks for the scheduler %s, and that one has not reacted for %s", u.Scheduler, Age(u.Waiting))
	switch {
	case u.Gone:
		s += ". The control plane runs in kube-system, and no pod of kube-scheduler is there"
	case u.Pod != "" && u.Reason != "":
		s += fmt.Sprintf(". Its pod %s in kube-system is not ready (%s)", u.Pod, u.Reason)
	case u.Pod != "":
		s += fmt.Sprintf(". Its pod %s in kube-system is not ready", u.Pod)
	case u.Runs:
		s += ". Its pod in kube-system is ready all the same"
	}
	return s
}

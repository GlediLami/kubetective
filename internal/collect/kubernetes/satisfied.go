package kubernetes

import (
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// A pod in phase Failed stays in the API after its controller replaced it. These
// say whether the controller has what it wants, so that such a pod is no fault.

func wanted(n *int32) int32 {
	if n == nil {
		return 1 // the API default
	}
	return *n
}

// NoneWanted reports a controller that makes no pod now: it is scaled to 0, or it is a Job
// that is suspended. Its failed pods have no next one.
func NoneWanted(o any) bool {
	switch o := o.(type) {
	case *appsv1.Deployment:
		return wanted(o.Spec.Replicas) == 0
	case *appsv1.ReplicaSet:
		return wanted(o.Spec.Replicas) == 0
	case *appsv1.StatefulSet:
		return wanted(o.Spec.Replicas) == 0
	case *appsv1.DaemonSet:
		return o.Status.ObservedGeneration > 0 && o.Status.ObservedGeneration >= o.Generation && o.Status.DesiredNumberScheduled == 0
	case *batchv1.Job:
		return o.Spec.Suspend != nil && *o.Spec.Suspend && !JobDone(o) && !jobHas(o, batchv1.JobFailed, batchv1.JobFailureTarget)
	}
	return false
}

// DeploymentReady reports that all replicas are ready and of the newest version. In
// a rollout, the old pods can be ready while every new one fails.
func DeploymentReady(d *appsv1.Deployment) bool {
	n := wanted(d.Spec.Replicas)
	return d.Status.ObservedGeneration >= d.Generation && d.Status.ReadyReplicas >= n && d.Status.UpdatedReplicas >= n
}

func ReplicaSetReady(r *appsv1.ReplicaSet) bool {
	return r.Status.ObservedGeneration >= r.Generation && r.Status.ReadyReplicas >= wanted(r.Spec.Replicas)
}

func StatefulSetReady(s *appsv1.StatefulSet) bool {
	return s.Status.ObservedGeneration >= s.Generation && s.Status.ReadyReplicas >= wanted(s.Spec.Replicas)
}

func DaemonSetReady(d *appsv1.DaemonSet) bool {
	return d.Status.ObservedGeneration >= d.Generation && d.Status.NumberReady > 0 && d.Status.NumberReady >= d.Status.DesiredNumberScheduled
}

func jobHas(j *batchv1.Job, types ...batchv1.JobConditionType) bool {
	for _, c := range j.Status.Conditions {
		for _, t := range types {
			if c.Type == t && c.Status == corev1.ConditionTrue {
				return true
			}
		}
	}
	return false
}

// JobDone reports a Job that finished its work, however many pods failed on the way.
func JobDone(j *batchv1.Job) bool {
	if jobHas(j, batchv1.JobFailed, batchv1.JobFailureTarget) {
		return false
	}
	if jobHas(j, batchv1.JobComplete, batchv1.JobSuccessCriteriaMet) {
		return true
	}
	// The condition comes a moment after the last pod. A Job without completions
	// is a work queue: it ends when one pod succeeded and none is left.
	if j.Spec.Completions == nil && wanted(j.Spec.Parallelism) != 1 {
		return j.Status.Succeeded > 0 && j.Status.Active == 0
	}
	return j.Status.Succeeded > 0 && j.Status.Succeeded >= wanted(j.Spec.Completions)
}

// JobTrying reports a Job that can still finish its work. When one index of an
// indexed Job has no tries left, the Job fails in the end.
func JobTrying(j *batchv1.Job) bool {
	if JobDone(j) || jobHas(j, batchv1.JobFailed, batchv1.JobFailureTarget) || j.Spec.Suspend != nil && *j.Spec.Suspend {
		return false
	}
	if j.Status.FailedIndexes != nil && *j.Status.FailedIndexes != "" {
		return false
	}
	return j.Status.Active > 0 || j.Status.Failed > 0 && j.Status.Failed <= backoffLimit(j)
}

func backoffLimit(j *batchv1.Job) int32 {
	if j.Spec.BackoffLimit == nil {
		return 6 // the API default
	}
	return *j.Spec.BackoffLimit
}

// FailedAt is when a failed pod stopped, or one that is done. An evicted pod may have no
// container statuses left, but its conditions changed when it was evicted.
func FailedAt(p *corev1.Pod) time.Time {
	at := p.CreationTimestamp.Time
	for _, c := range p.Status.Conditions {
		if c.LastTransitionTime.After(at) {
			at = c.LastTransitionTime.Time
		}
	}
	for _, s := range p.Status.ContainerStatuses {
		if t := s.State.Terminated; t != nil && t.FinishedAt.After(at) {
			at = t.FinishedAt.Time
		}
	}
	return at
}

// StoppedAt is when the last container of a failed pod ended. Its controller makes the
// next pod then. A condition about the sandbox can change some seconds later.
func StoppedAt(p *corev1.Pod) (at time.Time) {
	for _, s := range p.Status.ContainerStatuses {
		if t := s.State.Terminated; t != nil && t.FinishedAt.After(at) {
			at = t.FinishedAt.Time
		}
	}
	if !at.IsZero() {
		return at
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionFalse && !c.LastTransitionTime.IsZero() {
			return c.LastTransitionTime.Time
		}
	}
	return FailedAt(p)
}

// CanRepeat reports a failed pod that can be one of a loop: it was evicted, or its
// container ended with an error. A preemption and a node that is shut down are not about
// the workload, and a pod that its node rejected never ran.
func CanRepeat(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodFailed {
		return false
	}
	if p.Status.Reason != "" {
		return p.Status.Reason == "Evicted" && !strings.HasPrefix(p.Status.Message, "Pod was rejected")
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.DisruptionTarget && c.Status == corev1.ConditionTrue {
			return false
		}
	}
	for _, list := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses} {
		for _, s := range list {
			// Without a known end nobody saw how it went, such as after a node was lost.
			if t := s.State.Terminated; t != nil && t.ExitCode != 0 && t.Reason != "ContainerStatusUnknown" && t.Reason != "Unknown" {
				return true
			}
		}
	}
	return false
}

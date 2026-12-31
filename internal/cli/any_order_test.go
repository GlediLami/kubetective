package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

// The API lists pods by name, and a name says nothing about the age.
var orders = map[string]func(i, n int) int{
	"newest first": func(i, _ int) int { return i },
	"oldest first": func(i, n int) int { return n - 1 - i },
	"middle first": func(i, n int) int { return (i + n/2) % n },
}

func givenLimit(on bool) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Limits = amount(corev1.ResourceEphemeralStorage, "10Mi")
		if on {
			p.Annotations = map[string]string{limitRanger: "LimitRanger plugin set: ephemeral-storage limit for container app"}
		}
	}
}

// Most failed pods are read only in short, and any of them can be the first in the list.
// Who set the limit must not depend on that.
func TestTheLimitRangeOfAnyFailedPod(t *testing.T) {
	for order, place := range orders {
		for _, n := range []int{3, 5, 6, 14, 24, 81} {
			for _, given := range []bool{true, false} {
				pods := evictedAt(ownLimit, every(20*time.Second, time.Minute, n)...)
				objs := []runtime.Object{limitRange("disk", amount(corev1.ResourceEphemeralStorage, "10Mi"))}
				for i, o := range loses(1, pods...) {
					if p, ok := o.(*corev1.Pod); ok {
						if p.Spec = *p.Spec.DeepCopy(); p.Status.Phase == corev1.PodFailed {
							p.Name = fmt.Sprintf("own-abc12-%03d", place(i-6, n))
						}
						givenLimit(given)(p)
					}
					objs = append(objs, o)
				}
				if !given { // the workload has the limit itself
					objs[1].(*appsv1.Deployment).Spec.Template.Spec.Containers = objs[3].(*corev1.Pod).Spec.Containers
					objs[2].(*appsv1.ReplicaSet).Spec.Template.Spec.Containers = objs[3].(*corev1.Pod).Spec.Containers
				}
				res := diagnoseMany(t, objs, "deployment")
				top := topHypothesis(res)
				if top == nil || strings.Contains(top.Claim, "set by LimitRange disk and not by the workload") != given || (res.Who.Side == model.SideWorkload) == given {
					t.Errorf("%s, %d pods, given %v: %+v, %+v", order, n, given, top, res.Who)
				}
			}
		}
	}
}

// The code and the memory limit of a failed Job come from all of its pods too.
func TestAJobWithManyFailedPodsInAnyOrder(t *testing.T) {
	const n = 9
	job := func(place func(i, n int) int, end corev1.ContainerStateTerminated, limited bool) []runtime.Object {
		many := int32(20)
		objs := []runtime.Object{limitRange("mem", amount(corev1.ResourceMemory, "64Mi")), &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "own", Namespace: "prod", UID: "j", CreationTimestamp: ago(time.Hour)},
			Spec: batchv1.JobSpec{BackoffLimit: &many, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "own:1"}}}}}, Status: batchv1.JobStatus{Failed: n, Active: 1}}}
		for i := range n {
			at := time.Duration(i+1) * time.Minute
			e := end
			if e.FinishedAt = ago(at); i > 0 && e.Reason == "Error" {
				e.ExitCode = 2 // only the newest one ended with the code
			}
			p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("own-%02d", place(i, n)), Namespace: "prod", CreationTimestamp: ago(at + 30*time.Second), OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "own", UID: "j", Controller: ptr(true)}}},
				Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "own:1"}}},
				Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Terminated: &e}}}}}
			if limited {
				p.Spec.Containers[0].Resources.Limits = amount(corev1.ResourceMemory, "64Mi")
				p.Annotations = map[string]string{limitRanger: "LimitRanger plugin set: memory limit for container app"}
			}
			objs = append(objs, p)
		}
		return objs
	}
	for order, place := range orders {
		wantClaim(t, diagnoseMany(t, job(place, corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}, true), "job"), model.CatMemory, "memory limit 64Mi, set by LimitRange mem and not by the workload")
		if res := diagnoseMany(t, job(place, corev1.ContainerStateTerminated{ExitCode: 7, Reason: "Error"}, false), "job"); !strings.Contains(topHypothesis(res).Claim, "code 7") {
			t.Errorf("%s: %s", order, topHypothesis(res).Claim)
		}
	}
}

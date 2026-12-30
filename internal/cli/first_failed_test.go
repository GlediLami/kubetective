package cli

import (
	"fmt"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

// One of the parallel workers ran out of memory, and the others ended because they lost it.
// The first one has the cause, and so has one in the middle.
func TestTheFirstOfTheFailedPodsHasTheCause(t *testing.T) {
	for _, n := range []int{3, 5, 12} {
		for _, killed := range []int{0, 1} { // 0 is the first that ended
			if n-killed < 3 {
				continue
			}
			five, zero := int32(n), int32(0)
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "train", Namespace: "prod", UID: "j", CreationTimestamp: ago(20 * time.Minute)}, Spec: batchv1.JobSpec{Parallelism: &five, Completions: &five, BackoffLimit: &zero},
				Status: batchv1.JobStatus{Failed: int32(n), Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", LastTransitionTime: ago(time.Minute)}}}}
			objs := []runtime.Object{job}
			for i := range n {
				end := corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(time.Duration(120-5*i) * time.Second)}
				if i == killed {
					end.ExitCode, end.Reason = 137, "OOMKilled"
				}
				objs = append(objs, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("train-x%02d", n-i), Namespace: "prod", CreationTimestamp: ago(20 * time.Minute), Labels: map[string]string{"job-name": "train"}, OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "train", UID: "j", Controller: ptr(true)}}},
					Spec:   corev1.PodSpec{NodeName: "node-a", Containers: []corev1.Container{{Name: "app", Image: "train:1"}}},
					Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Terminated: &end}}}}})
			}
			res := said(t, objs, map[string]string{"prod/app": "ERROR lost connection to worker 3"}, "job", "train")
			if top := topHypothesis(res); top == nil || top.Category != model.CatMemory {
				t.Errorf("%d failed pods, %d was killed: %+v", n, killed, top)
			}
		}
	}
}

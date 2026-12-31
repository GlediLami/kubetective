package cli

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

// A claim that waits for its first pod waits for the scheduler too, so it is no second cause.
func TestClaimThatWaitsForTheScheduler(t *testing.T) {
	std := "std"
	class := func(m storagev1.VolumeBindingMode) *storagev1.StorageClass {
		return &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: std}, Provisioner: "disk.example.com", VolumeBindingMode: &m}
	}
	late, now := class(storagev1.VolumeBindingWaitForFirstConsumer), class(storagev1.VolumeBindingImmediate)
	says := eventOn("PersistentVolumeClaim", "a", "WaitForFirstConsumer", "waiting for first consumer to be created before binding")
	seen := func(p *corev1.Pod) {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/1 nodes are available: 1 pod has unbound immediate PersistentVolumeClaims."}}
	}
	for name, c := range map[string]struct {
		class  *storagev1.StorageClass
		event  runtime.Object
		change func(*corev1.Pod)
		refuse bool
		claim  bool // it is a cause of its own
		side   model.Side
	}{
		"it waits for its first pod":          {class: late, side: model.SidePlatform},
		"the event says it, without the read": {class: late, event: says, refuse: true, side: model.SidePlatform},
		"a class that binds at once":          {class: now, claim: true, side: model.SideUnclear},
		"nobody could read the class":         {class: late, refuse: true, claim: true, side: model.SideUnclear},
		"a scheduler looked at the pod":       {class: late, change: seen, claim: true},
	} {
		t.Run(name, func(t *testing.T) {
			objs := append([]runtime.Object{goodNode("node-a", nil), controlPlanePod("kube-apiserver", corev1.ConditionTrue), c.class}, waitsFor("a", "")...)
			for _, o := range objs {
				if p, ok := o.(*corev1.Pod); ok && p.Namespace == "prod" {
					p.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "a"}}}}
					if c.change != nil {
						c.change(p)
					}
				}
			}
			objs = append(objs, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "prod", CreationTimestamp: ago(300e9)},
				Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &std}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending}})
			if c.event != nil {
				objs = append(objs, c.event)
			}
			k := nodeCluster(objs)
			if c.refuse {
				refuse(k, kinds("storageclasses"))
			}
			res := investigateTarget(t, k, model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "a"})
			claim := false
			for _, h := range res.Hypotheses {
				claim = claim || h.Category == model.CatPVC
			}
			if claim != c.claim {
				t.Errorf("claim is a cause: %v, want %v: %+v", claim, c.claim, res.Hypotheses)
			}
			if c.side != "" {
				wantTop(t, res, model.CatScheduling, "No scheduler has looked at the pod")
				wantWho(t, res.Who, c.side, "")
			}
		})
	}
}

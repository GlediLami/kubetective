package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/GlediLami/kubetective/internal/model"
)

func readyFor(w workload, d time.Duration) workload {
	w.status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: ago(d)}}
	return w
}

// One more pod helps only a budget that is counted and needs a number of pods.
func TestNextStepForADrain(t *testing.T) {
	number := func(b *policyv1.PodDisruptionBudget) { v := intstr.FromInt32(1); b.Spec.MinAvailable = &v }
	none := func(b *policyv1.PodDisruptionBudget) { v := intstr.FromInt32(0); b.Spec.MaxUnavailable = &v }
	old := func(b *policyv1.PodDisruptionBudget) { b.Generation = 2; b.Status.ObservedGeneration = 1 }
	stale := func(b *policyv1.PodDisruptionBudget) {
		b.Status = policyv1.PodDisruptionBudgetStatus{ExpectedPods: 2, CurrentHealthy: 0, DesiredHealthy: 1}
	}
	gaveUp := func(b *policyv1.PodDisruptionBudget) {
		b.Status.Conditions = []metav1.Condition{{Type: policyv1.DisruptionAllowedCondition, Status: metav1.ConditionFalse, Reason: policyv1.SyncFailedReason, Message: "found no controllers for pod"}}
	}
	for name, c := range map[string]struct {
		change      func(*policyv1.PodDisruptionBudget)
		claim, next string
		side        model.Side
	}{
		"it needs one pod":            {number, "allows no eviction (minAvailable 1", "run one more pod behind PodDisruptionBudget api", model.SideSetup},
		"it lets none go":             {none, "allows no eviction (maxUnavailable 0", "let PodDisruptionBudget api allow one pod to go", model.SideSetup},
		"nobody counts it":            {old, "has not counted its pods", "find out why kube-controller-manager does not count the pods of PodDisruptionBudget api", model.SidePlatform},
		"it still counts old ones":    {stale, "still counts pods as not healthy that are ready", "find out why kube-controller-manager does not count the pods of PodDisruptionBudget api", model.SidePlatform},
		"the controller cannot count": {gaveUp, "cannot count its pods", "repair the selector of PodDisruptionBudget api", model.SideSetup},
	} {
		t.Run(name, func(t *testing.T) {
			w := readyFor(healthy("api"), time.Hour)
			k := nodeCluster([]runtime.Object{goodNode("node-a", cordon1), copyOn("node-b", w), fullBudget("api", "api", c.change)}, w)
			res := diagnose(t, k, "deployment", "api")
			wantTop(t, res, model.CatDrain, c.claim)
			wantWho(t, res.Who, c.side, "")
			if !strings.HasPrefix(topAction(res), c.next) {
				t.Errorf("next: %s", topAction(res))
			}
		})
	}
}

// A pod that got ready a moment ago is counted in a moment.
func TestDrainWithAPodThatJustGotReady(t *testing.T) {
	w := readyFor(healthy("api"), 10*time.Second)
	stale := fullBudget("api", "api", func(b *policyv1.PodDisruptionBudget) {
		b.Status = policyv1.PodDisruptionBudgetStatus{ExpectedPods: 2, CurrentHealthy: 1, DesiredHealthy: 1}
	})
	k := nodeCluster([]runtime.Object{goodNode("node-a", cordon1), copyOn("node-b", w), stale}, w)
	res := investigateTarget(t, k, model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"})
	if len(res.Hypotheses) != 0 || !strings.Contains(fmt.Sprint(res.EvidenceGaps), "the pods of PodDisruptionBudget api became ready less than a minute ago, and Kubernetes has not counted them yet") {
		t.Errorf("%+v %v", res.Hypotheses, res.EvidenceGaps)
	}
}

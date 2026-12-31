package upgrade

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// counted fills in the status like the disruption controller of Kubernetes 1.35
// (getExpectedPodCount, countHealthyPods and updatePdbStatus in disruption.go).
// replicas is the scale of the one controller, 0 when the pods have none.
func counted(b *policyv1.PodDisruptionBudget, pods []*corev1.Pod, replicas int) {
	expected, desired := replicas, 0
	if v := b.Spec.MaxUnavailable; v != nil {
		n, _ := intstr.GetScaledValueFromIntOrPercent(v, expected, true)
		desired = max(0, expected-n)
	} else if v := b.Spec.MinAvailable; v.Type == intstr.Int {
		expected, desired = len(pods), v.IntValue()
	} else {
		desired, _ = intstr.GetScaledValueFromIntOrPercent(v, expected, true)
	}
	healthy := 0
	for _, p := range pods {
		if p.DeletionTimestamp == nil && p.Status.Conditions[0].Status == corev1.ConditionTrue {
			healthy++
		}
	}
	allowed := healthy - desired
	if expected <= 0 || allowed <= 0 {
		allowed = 0
	}
	b.Status = policyv1.PodDisruptionBudgetStatus{CurrentHealthy: int32(healthy), DesiredHealthy: int32(desired), ExpectedPods: int32(expected), DisruptionsAllowed: int32(allowed)}
}

// refused answers like Create in eviction.go of Kubernetes 1.35.
func refused(p *corev1.Pod, b *policyv1.PodDisruptionBudget) bool {
	switch p.Status.Phase {
	case corev1.PodSucceeded, corev1.PodFailed, corev1.PodPending:
		return false
	}
	if p.DeletionTimestamp != nil {
		return false
	}
	if p.Status.Conditions[0].Status != corev1.ConditionTrue {
		if policy := b.Spec.UnhealthyPodEvictionPolicy; policy != nil && *policy == policyv1.AlwaysAllow {
			return false
		}
		if b.Status.CurrentHealthy >= b.Status.DesiredHealthy && b.Status.DesiredHealthy > 0 {
			return false
		}
	}
	return b.Status.ObservedGeneration < b.Generation || b.Status.DisruptionsAllowed <= 0
}

var evictionStates = map[string]func(*corev1.Pod){
	"healthy":   func(*corev1.Pod) {},
	"not ready": notReady,
	"pending":   func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending; notReady(p) },
	"finished":  func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded; notReady(p) },
	"failed":    func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed; notReady(p) },
	"unknown":   func(p *corev1.Pod) { p.Status.Phase = corev1.PodUnknown; notReady(p) },
	"leaving": func(p *corev1.Pod) {
		at := ago(0)
		p.DeletionTimestamp, p.Finalizers = &at, []string{jobFinalizer}
	},
}

func ruled(rule string, policy policyv1.UnhealthyPodEvictionPolicyType) *policyv1.PodDisruptionBudget {
	b := budget("web", 0, 0, 0, 0)
	b.Spec.MinAvailable = nil
	v := intstr.Parse(rule[4:])
	if rule[:3] == "min" {
		b.Spec.MinAvailable = &v
	} else {
		b.Spec.MaxUnavailable = &v
	}
	if policy != "" {
		b.Spec.UnhealthyPodEvictionPolicy = &policy
	}
	return b
}

// Every kind of pod with every kind of budget: the check says "blocks" exactly when
// the API refuses the eviction.
func TestBlocksWhatTheEvictionAPIRefuses(t *testing.T) {
	a, b, n := node("node-a"), node("node-b"), 0
	for state, change := range evictionStates {
		for _, owned := range []bool{true, false} {
			for _, rule := range []string{"min 0", "min 1", "min 2", "min 50%", "min 100%", "min 0%", "max 0", "max 1", "max 2", "max 50%", "max 0%", "max 100%"} {
				for _, policy := range []policyv1.UnhealthyPodEvictionPolicyType{"", policyv1.IfHealthyBudget, policyv1.AlwaysAllow} {
					for _, sister := range []string{"", "healthy", "not ready"} {
						for _, stale := range []bool{false, true} {
							name := fmt.Sprintf("%s, owned %v, %s, policy %q, sister %q, stale %v", state, owned, rule, policy, sister, stale)
							pods := []*corev1.Pod{pod("web", "aaaaa", "node-a", change)}
							if sister != "" {
								pods = append(pods, pod("web", "bbbbb", "node-b", evictionStates[sister]))
							}
							replicas, objs := 0, []runtime.Object{a, b}
							for _, p := range pods {
								if owned {
									replicas++
								} else {
									p.OwnerReferences = []metav1.OwnerReference{}
								}
								objs = append(objs, p)
							}
							pdb := ruled(rule, policy)
							counted(pdb, pods, replicas)
							if stale {
								pdb.Generation = 1
							}
							res := run(t, Options{Node: "node-a"}, append(objs, pdb)...)
							if got, want := res.Reaches(Blocks), refused(pods[0], pdb); got != want {
								t.Errorf("%s\nblocks %v, the API refuses %v (%+v)", name, got, want, pdb.Status)
							}
							n++
						}
					}
				}
			}
		}
	}
	if n != 7*2*12*3*3*2 {
		t.Errorf("%d cases", n)
	}
}

// Some of the same cases with the answer written down, so that the rules above are
// checked too.
func TestEvictionsByHand(t *testing.T) {
	for _, tc := range []struct {
		state  string
		owned  bool
		rule   string
		policy policyv1.UnhealthyPodEvictionPolicyType
		blocks bool
	}{
		{"healthy", true, "min 1", "", true}, {"healthy", true, "max 1", "", false}, {"healthy", true, "max 0", "", true},
		{"healthy", true, "min 50%", "", true}, {"healthy", true, "max 50%", "", false}, {"healthy", true, "min 0", "", false},
		{"healthy", false, "min 1", "", true}, {"healthy", false, "min 0", "", false}, {"healthy", false, "max 1", "", true},
		{"healthy", false, "max 100%", "", true}, {"healthy", false, "min 50%", "", true}, {"healthy", false, "max 1", policyv1.AlwaysAllow, true},
		{"not ready", true, "min 1", "", true}, {"not ready", true, "max 1", "", true}, {"not ready", true, "max 1", policyv1.IfHealthyBudget, true},
		{"not ready", true, "max 1", policyv1.AlwaysAllow, false}, {"not ready", true, "min 1", policyv1.AlwaysAllow, false},
		{"not ready", false, "max 1", "", true}, {"not ready", false, "max 1", policyv1.AlwaysAllow, false},
		{"pending", true, "min 1", "", false}, {"pending", false, "max 0", "", false}, {"finished", true, "min 1", "", false}, {"failed", false, "max 0", "", false},
	} {
		p, replicas := pod("web", "aaaaa", "node-a", evictionStates[tc.state]), 1
		if !tc.owned {
			p.OwnerReferences, replicas = nil, 0
		}
		b := ruled(tc.rule, tc.policy)
		counted(b, []*corev1.Pod{p}, replicas)
		if res := run(t, Options{Node: "node-a"}, node("node-a"), node("node-b"), p, b); res.Reaches(Blocks) != tc.blocks {
			t.Errorf("%+v: %s", tc, text(res))
		}
	}
}

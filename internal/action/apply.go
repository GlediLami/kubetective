package action

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/model"
)

const revisionAnnotation = "deployment.kubernetes.io/revision"

// Applier executes approved actions against a cluster. Every Apply result is
// recorded by the caller as an audit record.
type Applier struct {
	kc kubernetes.Interface
}

func NewApplier(kc kubernetes.Interface) *Applier { return &Applier{kc: kc} }

// Apply executes one action and returns a short human-readable result.
// It says what was asked for, not that it worked.
func (a *Applier) Apply(ctx context.Context, act Action) (string, error) {
	switch act.Type {
	case Rollback:
		return a.rollback(ctx, act.Target, act.Args["revision"])
	case RestartPod:
		return a.restartPod(ctx, act.Target)
	default:
		return "", fmt.Errorf("unsupported action type %q", act.Type)
	}
}

// rollback puts the pod template of an earlier revision back, as `kubectl rollout
// undo` does. It only asks for it: whether the pods come up is known later.
func (a *Applier) rollback(ctx context.Context, ref model.ResourceRef, to string) (string, error) {
	dep, err := a.kc.AppsV1().Deployments(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("get deployment: %w", err)
	}
	list, err := a.kc.AppsV1().ReplicaSets(ref.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list replicasets: %w", err)
	}
	var owned []*appsv1.ReplicaSet
	for i := range list.Items {
		if metav1.IsControlledBy(&list.Items[i], dep) {
			owned = append(owned, &list.Items[i])
		}
	}
	if len(owned) < 2 {
		return "", fmt.Errorf("deployment %s has no previous revision to roll back to (%d revision(s) found)", ref.Name, len(owned))
	}
	sort.Slice(owned, func(i, j int) bool { return revisionOf(owned[i]) > revisionOf(owned[j]) })
	cur := revisionOf(owned[0])
	var goal *appsv1.ReplicaSet
	for _, rs := range owned[1:] {
		n := revisionOf(rs)
		if n < cur && (to == "" || to == previous || to == strconv.Itoa(n)) {
			goal = rs
			break
		}
	}
	if goal == nil {
		if to != "" && to != previous {
			return "", fmt.Errorf("deployment %s has no earlier revision %s any more (current %d). Investigate again", ref.Name, to, cur)
		}
		return "", fmt.Errorf("deployment %s has no revision below current (%d)", ref.Name, cur)
	}

	// Strategic merge on DeploymentSpec.Template would recursively MERGE the
	// template (annotations maps merge; only lists replace) - kubectl rollout
	// undo therefore does a full Update with the previous template, and so do
	// we: replace the template wholesale, drop the revision annotation. The hash
	// label belongs to the ReplicaSet.
	dep.Spec.Template = *goal.Spec.Template.DeepCopy()
	delete(dep.Spec.Template.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
	delete(dep.Annotations, revisionAnnotation)
	if _, err := a.kc.AppsV1().Deployments(ref.Namespace).Update(ctx, dep, metav1.UpdateOptions{}); err != nil {
		return "", fmt.Errorf("update deployment: %w", err)
	}
	return fmt.Sprintf("rollback of deployment/%s to revision %d requested (template from replicaset %s)", ref.Name, revisionOf(goal), goal.Name), nil
}

func revisionOf(rs *appsv1.ReplicaSet) int {
	n, _ := strconv.Atoi(rs.Annotations[revisionAnnotation])
	return n
}

// restartPod deletes the pod; its controller recreates it.
func (a *Applier) restartPod(ctx context.Context, ref model.ResourceRef) (string, error) {
	if err := a.kc.CoreV1().Pods(ref.Namespace).Delete(ctx, ref.Name, metav1.DeleteOptions{}); err != nil {
		return "", fmt.Errorf("delete pod: %w", err)
	}
	return fmt.Sprintf("deleted pod/%s - controller will recreate it", ref.Name), nil
}

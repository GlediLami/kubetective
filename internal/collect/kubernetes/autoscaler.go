package kubernetes

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// Why an autoscaler cannot read what it has to scale.
const (
	TargetMissing   = "missing"   // a read confirms that it does not exist
	TargetUnchecked = "unchecked" // the controller did not find it, and nobody else looked
	TargetNoKind    = "no-kind"   // the cluster does not have such a kind
	TargetNoScale   = "no-scale"  // the kind has no number of replicas to set
	TargetJustMade  = "just-made" // it exists again, and the controller has not looked since
)

// LostTarget is the scaleTargetRef of an autoscaler that leads nowhere.
type LostTarget struct {
	Problem string
	// Made is when a target that exists again was created.
	Made time.Time
}

// FindLostTarget says what is wrong with the target of an autoscaler, or returns nil when
// the target is not the problem. The controller names it, and a read confirms it, because
// its condition can be older than the target. The error is that of the read.
func FindLostTarget(ctx context.Context, client kubernetes.Interface, hpa *autoscalingv2.HorizontalPodAutoscaler, now time.Time) (*LostTarget, error) {
	i := slices.IndexFunc(hpa.Status.Conditions, func(c autoscalingv2.HorizontalPodAutoscalerCondition) bool {
		return c.Type == autoscalingv2.AbleToScale && c.Status == corev1.ConditionFalse && c.Reason == "FailedGetScale" && now.Sub(c.LastTransitionTime.Time) >= HPAGrace
	})
	if i < 0 || now.Sub(hpa.CreationTimestamp.Time) < time.Minute {
		return nil, nil
	}
	ref, msg := hpa.Spec.ScaleTargetRef, hpa.Status.Conditions[i].Message
	kind := scalable(ref)
	switch {
	case strings.Contains(msg, "no matches for kind"), strings.Contains(strings.ToLower(msg), "invalid api version"):
		return &LostTarget{Problem: TargetNoKind}, nil
	case strings.Contains(msg, "could not find the requested resource") && kind == "":
		return &LostTarget{Problem: TargetNoScale}, nil
	case !strings.Contains(msg, "not found"):
		return nil, nil
	}
	var made time.Time
	var err error
	switch kind {
	case "deployment":
		o, e := client.AppsV1().Deployments(hpa.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err = e; e == nil {
			made = o.CreationTimestamp.Time
		}
	case "statefulset":
		o, e := client.AppsV1().StatefulSets(hpa.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err = e; e == nil {
			made = o.CreationTimestamp.Time
		}
	default:
		return &LostTarget{Problem: TargetUnchecked}, nil
	}
	switch {
	case apierrors.IsNotFound(err):
		return &LostTarget{Problem: TargetMissing}, nil
	case err != nil:
		return &LostTarget{Problem: TargetUnchecked}, err
	case now.Sub(made) < HPAGrace:
		return &LostTarget{Problem: TargetJustMade, Made: made}, nil
	}
	return nil, nil
}

// scalable is the kind of a target that is read here, or "".
func scalable(ref autoscalingv2.CrossVersionObjectReference) string {
	gv, err := schema.ParseGroupVersion(ref.APIVersion)
	if err != nil || gv.Group != "apps" && ref.APIVersion != "" {
		return ""
	}
	if ref.Kind == "Deployment" || ref.Kind == "StatefulSet" {
		return strings.ToLower(ref.Kind)
	}
	return ""
}

func (c *run) autoscalers(ctx context.Context, ns string) ([]autoscalingv2.HorizontalPodAutoscaler, error) {
	l, err := collect.List(ctx, "horizontalpodautoscalers/"+ns, func() (*autoscalingv2.HorizontalPodAutoscalerList, error) {
		return c.client.AutoscalingV2().HorizontalPodAutoscalers(ns).List(ctx, metav1.ListOptions{})
	})
	if err != nil {
		c.unread(err, "horizontalpodautoscalers", ns)
		return nil, err
	}
	return l.Items, nil
}

// collectAutoscaler reads an autoscaler, and the workload that it scales.
func (c *run) collectAutoscaler(ctx context.Context, scope *collect.ScopePlan, ns, name string) ([]model.Observation, []model.SourceRef, error) {
	all, err := c.autoscalers(ctx, ns)
	if err != nil {
		return nil, nil, fmt.Errorf("list horizontalpodautoscalers in namespace %s: %w", ns, err)
	}
	i := slices.IndexFunc(all, func(h autoscalingv2.HorizontalPodAutoscaler) bool { return h.Name == name })
	if i < 0 {
		return nil, nil, apierrors.NewNotFound(schema.GroupResource{Group: "autoscaling", Resource: "horizontalpodautoscalers"}, name)
	}
	hpa := &all[i]
	c.noteOwner("hpa", ns, name, hpa.ObjectMeta)
	ref := model.SourceRef{System: "k8s", Query: "list horizontalpodautoscalers in namespace " + ns}
	refs := []model.SourceRef{ref}
	var obs []model.Observation
	if target := hpa.Spec.ScaleTargetRef; scalable(target) != "" {
		var r []model.SourceRef
		if target.Kind == "Deployment" {
			obs, r, err = c.collectDeployment(ctx, scope, ns, target.Name)
		} else {
			obs, r, err = c.collectOwned(ctx, scope, target.Kind, ns, target.Name)
		}
		if err != nil && !apierrors.IsNotFound(err) && !refused(err) {
			return obs, refs, err
		}
		refs = append(refs, r...)
	}
	if !slices.ContainsFunc(obs, func(o model.Observation) bool { return o.Kind == "hpa.state" && o.Resource.Name == name }) {
		obs = append(obs, c.autoscalerState(ctx, hpa, ref))
	}
	if evs, err := c.eventsFor(ctx, ns, "HorizontalPodAutoscaler", name, scope.Window); err == nil {
		obs = append(obs, evs...)
	}
	return obs, refs, nil
}

func (c *run) autoscalerState(ctx context.Context, hpa *autoscalingv2.HorizontalPodAutoscaler, ref model.SourceRef) model.Observation {
	current, target := int64(hpa.Status.CurrentReplicas), hpa.Spec.ScaleTargetRef
	minReplicas := int64(1)
	if hpa.Spec.MinReplicas != nil {
		minReplicas = int64(*hpa.Spec.MinReplicas)
	}
	payload := map[string]any{
		"min_replicas":     minReplicas,
		"max_replicas":     int64(hpa.Spec.MaxReplicas),
		"current_replicas": current,
		"desired_replicas": int64(hpa.Status.DesiredReplicas),
		"target":           hpa.Spec.Metrics,
		"workload":         target.Name,
		"at_max":           current >= int64(hpa.Spec.MaxReplicas),
	}
	lost, err := FindLostTarget(ctx, c.client, hpa, c.now)
	c.unread(err, scalable(target)+"s", hpa.Namespace)
	cond := HPAProblem(hpa, c.now)
	switch {
	case lost != nil && lost.Problem == TargetJustMade:
		cond = nil
	case lost != nil:
		l := map[string]any{"problem": lost.Problem, "target_kind": target.Kind, "api_version": target.APIVersion}
		if s := c.meant(ctx, hpa, lost.Problem); s != "" {
			l["similar"] = []string{s}
		}
		payload["lost_target"] = l
	}
	if cond != nil {
		payload["inactive"] = map[string]any{"type": string(cond.Type), "reason": cond.Reason, "message": cond.Message}
	}
	return collect.NewObservation("hpa.state", ref, hpa.CreationTimestamp.Time,
		model.ResourceRef{Kind: "hpa", Namespace: hpa.Namespace, Name: hpa.Name}, payload, 1.0)
}

// meant is the one workload that the autoscaler can be about, as kind/name. When several
// have a similar name, or the only one has an autoscaler already, nobody knows.
func (c *run) meant(ctx context.Context, hpa *autoscalingv2.HorizontalPodAutoscaler, problem string) string {
	if problem != TargetMissing && problem != TargetNoKind {
		return ""
	}
	name := hpa.Spec.ScaleTargetRef.Name
	var same, close []string
	for _, kind := range []string{"deployment", "statefulset"} {
		for _, s := range c.similar(ctx, kind, model.ResourceRef{Kind: kind, Namespace: hpa.Namespace, Name: name}) {
			if s == kind+"/"+name {
				same = append(same, s)
			}
			close = append(close, s)
		}
	}
	if len(same) > 0 {
		close = same
	}
	all, err := c.autoscalers(ctx, hpa.Namespace)
	if len(close) != 1 || err != nil || slices.ContainsFunc(all, func(h autoscalingv2.HorizontalPodAutoscaler) bool {
		return h.Name != hpa.Name && strings.EqualFold(h.Spec.ScaleTargetRef.Kind+"/"+h.Spec.ScaleTargetRef.Name, close[0])
	}) {
		return ""
	}
	return close[0]
}

// scalersOf are the autoscalers that name a workload as their target.
func (c *run) scalersOf(ctx context.Context, kind string, t model.ResourceRef) []string {
	if kind != "deployment" && kind != "statefulset" {
		return nil
	}
	all, _ := c.autoscalers(ctx, t.Namespace)
	var out []string
	for i := range all {
		if ref := all[i].Spec.ScaleTargetRef; scalable(ref) == kind && ref.Name == t.Name {
			out = append(out, all[i].Name)
		}
	}
	return out
}

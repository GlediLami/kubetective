package cli

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

const cannotGetScale = "the HPA controller was unable to get the target's current scale: "

// scaler is an autoscaler that cannot read its target, in the words of its controller.
func scaler(name, apiVersion, kind, target, why string) *autoscalingv2.HorizontalPodAutoscaler {
	return &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: ago(2 * time.Hour)},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: apiVersion, Kind: kind, Name: target}, MaxReplicas: 8},
		Status: autoscalingv2.HorizontalPodAutoscalerStatus{Conditions: []autoscalingv2.HorizontalPodAutoscalerCondition{
			{Type: autoscalingv2.AbleToScale, Status: corev1.ConditionFalse, Reason: "FailedGetScale", Message: cannotGetScale + why, LastTransitionTime: ago(time.Hour)}}}}
}

// withPods has a Deployment that counts its pod, so that a scan sees nothing wrong with it.
func withPods(w workload) []runtime.Object {
	objs := w.objects()
	objs[0].(*appsv1.Deployment).Status.Replicas = 1
	return objs
}

func TestAutoscalerWithoutItsTarget(t *testing.T) {
	const gone = `deployments.apps "shop" not found`
	other := scaler("web", "apps/v1", "Deployment", "shop-web", "")
	other.Status.Conditions = nil
	for name, c := range map[string]struct {
		hpa   *autoscalingv2.HorizontalPodAutoscaler
		objs  []workload
		more  []runtime.Object
		claim string
		next  []string
		not   string
	}{
		"renamed": {scaler("shop", "apps/v1", "Deployment", "shop", gone), []workload{healthy("shop-web")}, nil,
			"HorizontalPodAutoscaler shop cannot scale: its target Deployment shop does not exist",
			[]string{"set scaleTargetRef of hpa/shop", "deployment/shop-web has a similar name"}, ""},
		"two could be meant": {scaler("shop", "apps/v1", "Deployment", "shop", gone), []workload{healthy("shop-web"), healthy("shop-api")}, nil,
			"its target Deployment shop does not exist", []string{"set scaleTargetRef of hpa/shop"}, "similar name"},
		"the similar one is scaled already": {scaler("shop", "apps/v1", "Deployment", "shop", gone), []workload{healthy("shop-web")}, []runtime.Object{other},
			"its target Deployment shop does not exist", []string{"set scaleTargetRef of hpa/shop"}, "similar name"},
		"nothing is similar": {scaler("shop", "apps/v1", "Deployment", "shop", gone), []workload{healthy("billing")}, nil,
			"its target Deployment shop does not exist", []string{"set scaleTargetRef of hpa/shop"}, "billing"},
		"it is a deployment": {scaler("shop", "apps/v1", "StatefulSet", "shop", `statefulsets.apps "shop" not found`), []workload{healthy("shop")}, nil,
			"its target StatefulSet shop does not exist", []string{"deployment/shop has that name"}, ""},
		"wrong kind": {scaler("shop", "apps/v1", "Deploymnt", "shop", `no matches for kind "Deploymnt" in group "apps"`), []workload{healthy("shop")}, nil,
			"the cluster has no kind Deploymnt in the API group apps", []string{"correct kind and apiVersion", "deployment/shop has that name"}, ""},
		"wrong group": {scaler("shop", "v1", "Deployment", "shop", `no matches for kind "Deployment" in group ""`), []workload{healthy("shop")}, nil,
			"the cluster has no kind Deployment in the core API group", []string{"correct kind and apiVersion"}, ""},
		"kind without replicas": {scaler("shop", "apps/v1", "DaemonSet", "shop", "the server could not find the requested resource"), nil, nil,
			"the API has no scale for its target DaemonSet shop", []string{"hpa/shop"}, ""},
	} {
		t.Run(strings.ReplaceAll(name, " ", "-"), func(t *testing.T) {
			objs := append([]runtime.Object{c.hpa}, c.more...)
			res := diagnose(t, cluster(objs, c.objs...), "hpa", "shop")
			wantTop(t, res, model.CatAutoscaling, c.claim)
			wantWho(t, res.Who, model.SideWorkload, "scaleTargetRef")
			wantNext(t, res, c.next...)
			if c.not != "" {
				notNext(t, res, c.not)
			}
			for _, w := range c.objs {
				objs = append(objs, withPods(w)...)
			}
			r, text := scanText(t, objs)
			if len(r.Items) != 1 || r.Items[0].Target.String() != "hpa/prod/shop" || !strings.Contains(r.Items[0].Cause, c.claim) ||
				!strings.Contains(text, "kubetective investigate hpa/shop -n prod") {
				t.Errorf("scan:\n%s", text)
			}
		})
	}
}

// The controller says "not found" about a kind that nobody reads here, or that this
// account may not read. That is its word, and not a check.
func TestAutoscalerTargetThatIsNotChecked(t *testing.T) {
	rollout := scaler("shop", "argoproj.io/v1alpha1", "Rollout", "shop", `rollouts.argoproj.io "shop" not found`)
	res := diagnose(t, cluster([]runtime.Object{rollout}), "hpa", "shop")
	wantTop(t, res, model.CatAutoscaling, "its controller did not find the target Rollout shop. Whether it exists was not checked")
	wantWho(t, res.Who, model.SideUnclear, "")

	c := cluster([]runtime.Object{scaler("shop", "apps/v1", "Deployment", "shop", `deployments.apps "shop" not found`)})
	c.PrependReactor("*", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "", nil)
	})
	res = investigateTarget(t, c, model.ResourceRef{Kind: "hpa", Namespace: "prod", Name: "shop"})
	wantTop(t, res, model.CatAutoscaling, "Whether it exists was not checked")
	if !strings.Contains(gapsOf(res), "no permission to read deployments") {
		t.Errorf("gaps: %s", gapsOf(res))
	}
}

func TestAutoscalerThatHasItsTarget(t *testing.T) {
	noMetric := scaler("shop", "apps/v1", "Deployment", "shop", "")
	noMetric.Status.Conditions = []autoscalingv2.HorizontalPodAutoscalerCondition{{Type: autoscalingv2.ScalingActive, Status: corev1.ConditionFalse, Reason: "FailedGetExternalMetric", LastTransitionTime: ago(time.Hour),
		Message: "unable to get external metric prod/queue_depth/nil: unable to fetch metrics from external metrics API: the server could not find the requested resource (get queue_depth.external.metrics.k8s.io)"}}
	res := diagnose(t, cluster([]runtime.Object{noMetric}, healthy("shop")), "hpa", "shop")
	wantTop(t, res, model.CatAutoscaling, "no metrics adapter serves the external metrics API")
	if r, text := scanText(t, append([]runtime.Object{noMetric}, withPods(healthy("shop"))...)); len(r.Items) != 1 || r.Items[0].Target.String() != "deployment/prod/shop" {
		t.Errorf("scan:\n%s", text)
	}

	off := scaler("shop", "apps/v1", "Deployment", "shop", "")
	off.Status.Conditions = []autoscalingv2.HorizontalPodAutoscalerCondition{{Type: autoscalingv2.AbleToScale, Status: corev1.ConditionTrue, Reason: "SucceededGetScale", LastTransitionTime: ago(time.Hour)},
		{Type: autoscalingv2.ScalingActive, Status: corev1.ConditionFalse, Reason: "ScalingDisabled", Message: "scaling is disabled since the replica count of the target is zero", LastTransitionTime: ago(time.Hour)}}
	zero := int32(0)
	stopped := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "prod", CreationTimestamp: ago(time.Hour)}, Spec: appsv1.DeploymentSpec{Replicas: &zero}}
	if top := topHypothesis(diagnose(t, cluster([]runtime.Object{off, stopped}), "hpa", "shop")); top != nil && top.Category == model.CatAutoscaling {
		t.Errorf("switched off by zero replicas: %q", top.Claim)
	}

	// The Deployment came back a moment ago, and the autoscaler has not looked again.
	back := healthy("shop")
	back.age = 40 * time.Second
	old := scaler("shop", "apps/v1", "Deployment", "shop", `deployments.apps "shop" not found`)
	for _, at := range []string{"hpa", "deployment"} {
		if top := topHypothesis(diagnose(t, cluster([]runtime.Object{old}, back), at, "shop")); top != nil {
			t.Errorf("%s: %q", at, top.Claim)
		}
	}
	if r, text := scanText(t, append([]runtime.Object{old}, withPods(back)...)); len(r.Items) != 0 || !strings.Contains(text, "hpa/prod/shop") {
		t.Errorf("scan:\n%s", text)
	}

	quiet(t, diagnose(t, cluster([]runtime.Object{&autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "prod", CreationTimestamp: ago(time.Hour)},
		Spec: old.Spec}}, healthy("shop")), "hpa", "shop"))
}

func TestInvestigateTheMissingTargetOfAnAutoscaler(t *testing.T) {
	build := func() *fake.Clientset {
		return cluster([]runtime.Object{scaler("shop-scale", "apps/v1", "Deployment", "shop", `deployments.apps "shop" not found`)}, healthy("shop-web"))
	}
	res := investigateTarget(t, build(), model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "shop"})
	if got := gapsOf(res); !strings.Contains(got, "deployment/shop does not exist in namespace prod") ||
		!strings.Contains(got, "HorizontalPodAutoscaler shop-scale still has it as its target") || !strings.Contains(got, "Did you mean deployment/shop-web?") {
		t.Errorf("gaps: %s", got)
	}
	if got := gapsOf(investigateTarget(t, build(), model.ResourceRef{Kind: "statefulset", Namespace: "prod", Name: "shop"})); strings.Contains(got, "Autoscaler") {
		t.Errorf("another kind: %s", got)
	}
	if got := gapsOf(investigateTarget(t, build(), model.ResourceRef{Kind: "hpa", Namespace: "prod", Name: "shop"})); !strings.Contains(got, "hpa/shop does not exist in namespace prod. Did you mean hpa/shop-scale?") {
		t.Errorf("missing autoscaler: %s", got)
	}
}

func gapsOf(res *api.InvestigationResult) string {
	var out []string
	for _, g := range res.EvidenceGaps {
		out = append(out, g.Description)
	}
	return strings.Join(out, "\n")
}

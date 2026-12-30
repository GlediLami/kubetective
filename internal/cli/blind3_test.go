package cli

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The cases that the blind test for 1.7 missed, and others of the same kind.

// adds is a pod that differs from the template of its ReplicaSet. change edits the
// pod, after the template was copied from it.
func adds(w workload, change func(*corev1.Pod)) []runtime.Object {
	objs := w.objects()
	pod := objs[2].(*corev1.Pod)
	objs[1].(*appsv1.ReplicaSet).Spec.Template = *(&corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: pod.Labels}, Spec: pod.Spec}).DeepCopy()
	if pod.Annotations == nil {
		pod.Annotations = map[string]string{}
	}
	change(pod)
	return objs
}

func amount(name corev1.ResourceName, q string) corev1.ResourceList {
	return corev1.ResourceList{name: resource.MustParse(q)}
}

const limitRanger = "kubernetes.io/limit-ranger"

func limitRange(name string, limits corev1.ResourceList) *corev1.LimitRange {
	return &corev1.LimitRange{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod"},
		Spec: corev1.LimitRangeSpec{Limits: []corev1.LimitRangeItem{{Type: corev1.LimitTypeContainer, Default: limits, DefaultRequest: limits}}}}
}

func outOfMemory() workload {
	w := oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute)
	w.spec.Containers[0].Resources.Limits = nil
	return w
}

// wantClaim is wantTop without the score.
func wantClaim(t *testing.T, res *api.InvestigationResult, cat model.HypothesisCategory, claim string) {
	t.Helper()
	top := topHypothesis(res)
	if top == nil {
		t.Fatalf("no hypothesis, want %s (status %s)", cat, res.Incident.Status)
	}
	if top.Category != cat || !strings.Contains(top.Claim, claim) {
		t.Fatalf("top = %s %q, want %s containing %q", top.Category, top.Claim, cat, claim)
	}
}

func topAction(res *api.InvestigationResult) string {
	if len(res.Recommendations) == 0 {
		return ""
	}
	return res.Recommendations[0].Action
}

func wantNext(t *testing.T, res *api.InvestigationResult, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(topAction(res), p) {
			t.Errorf("next step %q does not say %q", topAction(res), p)
		}
	}
}

func notNext(t *testing.T, res *api.InvestigationResult, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(topAction(res), p) {
			t.Errorf("next step %q says %q", topAction(res), p)
		}
	}
}

func TestMemoryLimitThatTheWorkloadNeverSet(t *testing.T) {
	set := func(annotations map[string]string) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			p.Spec.Containers[0].Resources.Limits = amount(corev1.ResourceMemory, "32Mi")
			for k, v := range annotations {
				p.Annotations[k] = v
			}
		}
	}
	ranged := map[string]string{limitRanger: "LimitRanger plugin set: memory request for container app; memory limit for container app"}
	t.Run("a LimitRange", func(t *testing.T) {
		objs := append(adds(outOfMemory(), set(ranged)), limitRange("defaults", amount(corev1.ResourceMemory, "32Mi")), limitRange("other", amount(corev1.ResourceCPU, "1")))
		res := diagnose(t, fake.NewSimpleClientset(objs...), "deployment", "cache")
		wantTop(t, res, model.CatMemory, "memory limit 32Mi, set by LimitRange defaults and not by the workload")
		wantWho(t, res.Who, model.SideSetup, "LimitRange defaults")
		wantNext(t, res, "limitrange/defaults", "deployment/cache")
	})
	t.Run("a LimitRange that cannot be read", func(t *testing.T) {
		c := fake.NewSimpleClientset(append(adds(outOfMemory(), set(ranged)), limitRange("defaults", amount(corev1.ResourceMemory, "32Mi")))...)
		refuse(c, func(_, resource, _ string) bool { return resource == "limitranges" })
		res := diagnoseWith(t, c, extensions{}, "deployment", "cache")
		wantTop(t, res, model.CatMemory, "set by a LimitRange and not by the workload")
		wantWho(t, res.Who, model.SideSetup, "a LimitRange")
		if !strings.Contains(mustJSON(t, res.EvidenceGaps), "limitranges") {
			t.Errorf("the refused read is not visible: %+v", res.EvidenceGaps)
		}
	})
	t.Run("a VPA", func(t *testing.T) {
		res := diagnose(t, fake.NewSimpleClientset(adds(outOfMemory(), set(map[string]string{"vpaUpdates": "Pod resources updated by cache-vpa: container 0: memory request, memory limit"}))...), "deployment", "cache")
		wantTop(t, res, model.CatMemory, "set by VerticalPodAutoscaler cache-vpa and not by the workload")
		wantWho(t, res.Who, model.SideSetup, "VerticalPodAutoscaler cache-vpa")
		wantNext(t, res, "VerticalPodAutoscaler cache-vpa", "deployment/cache")
	})
	t.Run("something without a mark", func(t *testing.T) {
		res := diagnose(t, fake.NewSimpleClientset(adds(outOfMemory(), set(nil))...), "deployment", "cache")
		wantTop(t, res, model.CatMemory, "not set by the workload")
		wantWho(t, res.Who, model.SideSetup, "deployment/cache")
	})
	t.Run("the workload sets it", func(t *testing.T) {
		w := oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute)
		res := diagnose(t, fake.NewSimpleClientset(adds(w, func(p *corev1.Pod) {
			// Only the CPU came from the LimitRange.
			p.Annotations[limitRanger] = "LimitRanger plugin set: cpu limit for container app"
			p.Spec.Containers[0].Resources.Limits[corev1.ResourceCPU] = resource.MustParse("1")
		})...), "deployment", "cache")
		wantWho(t, res.Who, model.SideWorkload, "its own memory limit of 128Mi")
		wantNext(t, res, "raise the memory limit above 128Mi", "deployment/cache")
	})
	t.Run("a resize after the start", func(t *testing.T) {
		w := oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute)
		res := diagnose(t, fake.NewSimpleClientset(adds(w, set(nil))...), "deployment", "cache")
		wantWho(t, res.Who, model.SideUnclear, "another memory limit")
	})
	t.Run("another container is the one that was killed", func(t *testing.T) {
		w := oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute)
		res := diagnose(t, fake.NewSimpleClientset(adds(w, func(p *corev1.Pod) {
			p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: "proxy", Resources: corev1.ResourceRequirements{Limits: amount(corev1.ResourceMemory, "64Mi")}})
		})...), "deployment", "cache")
		wantTop(t, res, model.CatMemory, "memory limit 128Mi")
		wantWho(t, res.Who, model.SideWorkload, "128Mi")
	})
	t.Run("a sidecar that something added", func(t *testing.T) {
		w := oomKilled(waiting("CrashLoopBackOff", "back-off"), false, time.Minute)
		res := diagnose(t, fake.NewSimpleClientset(adds(w, func(p *corev1.Pod) {
			p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: "istio-proxy", Resources: corev1.ResourceRequirements{Limits: amount(corev1.ResourceMemory, "64Mi")}})
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", Ready: true, State: running(true, time.Hour)}, p.Status.ContainerStatuses[0]}
			p.Status.ContainerStatuses[1].Name = "istio-proxy"
		})...), "deployment", "cache")
		wantTop(t, res, model.CatMemory, "memory limit 64Mi")
		wantWho(t, res.Who, model.SideSetup, "istio-proxy")
	})
}

func TestOtherSettingsThatTheWorkloadNeverSet(t *testing.T) {
	t.Run("CPU", func(t *testing.T) {
		w := notReady("api", nil)
		objs := append(adds(w, func(p *corev1.Pod) {
			p.Annotations[limitRanger] = "LimitRanger plugin set: cpu, memory request for container app; cpu, memory limit for container app"
			p.Spec.Containers[0].Resources.Limits = amount(corev1.ResourceCPU, "10m")
		}), limitRange("small", amount(corev1.ResourceCPU, "10m")), event("api-abc12-x1", "Unhealthy", "Readiness probe failed: context deadline exceeded", 9))
		res := diagnose(t, fake.NewSimpleClientset(objs...), "deployment", "api")
		wantClaim(t, res, model.CatCPU, "set by LimitRange small and not by the workload")
		wantWho(t, res.Who, model.SideSetup, "LimitRange small")
		wantNext(t, res, "limitrange/small", "deployment/api")
	})
	t.Run("ephemeral storage", func(t *testing.T) {
		w := healthy("api")
		w.status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: `Container app exceeded its local ephemeral storage limit "50Mi". `}
		res := diagnose(t, fake.NewSimpleClientset(adds(w, func(p *corev1.Pod) {
			p.Annotations[limitRanger] = "LimitRanger plugin set: ephemeral-storage limit for container app"
			p.Spec.Containers[0].Resources.Limits = amount(corev1.ResourceEphemeralStorage, "50Mi")
		})...), "deployment", "api")
		wantTop(t, res, model.CatStorage, "")
		wantWho(t, res.Who, model.SideSetup, "a LimitRange")
		wantNext(t, res, "LimitRange", "deployment/api")
	})
	pendingPod := func(own string, change func(*corev1.Pod)) *api.InvestigationResult {
		w := healthy("api")
		w.age = 10 * time.Minute
		w.status = corev1.PodStatus{Phase: corev1.PodPending}
		if own != "" {
			w.spec.Containers[0].Resources.Requests = amount(corev1.ResourceMemory, own)
		}
		objs := adds(w, func(p *corev1.Pod) { p.Spec.NodeName = ""; change(p) })
		n := node(corev1.ConditionTrue)
		n.Status.Allocatable = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi"), corev1.ResourceCPU: resource.MustParse("4")}
		return diagnose(t, fake.NewSimpleClientset(append(objs, n, event("api-abc12-x1", "FailedScheduling", "0/1 nodes are available: 1 Insufficient memory.", 3))...), "deployment", "api")
	}
	byDefault := func(p *corev1.Pod) {
		p.Annotations[limitRanger] = "LimitRanger plugin set: memory request for container app"
		p.Spec.Containers[0].Resources.Requests = amount(corev1.ResourceMemory, "8Gi")
	}
	t.Run("a request that fits no node", func(t *testing.T) {
		res := pendingPod("", byDefault)
		wantTop(t, res, model.CatScheduling, "8Gi of memory")
		wantWho(t, res.Who, model.SideSetup, "a LimitRange")
		wantNext(t, res, "LimitRange", "deployment/api")
	})
	t.Run("an own request that fits no node", func(t *testing.T) {
		wantWho(t, pendingPod("8Gi", func(*corev1.Pod) {}).Who, model.SideWorkload, "8Gi")
	})
	t.Run("a request that follows from the own limit", func(t *testing.T) {
		w := healthy("api")
		w.status, w.age = corev1.PodStatus{Phase: corev1.PodPending}, 10*time.Minute
		w.spec.Containers[0].Resources.Limits = amount(corev1.ResourceMemory, "8Gi")
		n := node(corev1.ConditionTrue)
		n.Status.Allocatable = amount(corev1.ResourceMemory, "4Gi")
		objs := adds(w, func(p *corev1.Pod) {
			p.Spec.NodeName = ""
			p.Spec.Containers[0].Resources.Requests = amount(corev1.ResourceMemory, "8Gi")
		})
		res := diagnose(t, fake.NewSimpleClientset(append(objs, n, event("api-abc12-x1", "FailedScheduling", "0/1 nodes are available: 1 Insufficient memory.", 3))...), "deployment", "api")
		wantWho(t, res.Who, model.SideWorkload, "8Gi")
	})
	t.Run("an image that a webhook rewrote", func(t *testing.T) {
		w := brokenImage("api")
		w.status.ContainerStatuses[0].State = waiting("ImagePullBackOff", "Back-off pulling image: manifest unknown: not found")
		own := diagnose(t, fake.NewSimpleClientset(adds(w, func(*corev1.Pod) {})...), "deployment", "api")
		wantWho(t, own.Who, model.SideWorkload, "")
		res := diagnose(t, fake.NewSimpleClientset(adds(w, func(p *corev1.Pod) { p.Spec.Containers[0].Image = "mirror.corp/api:v9" })...), "deployment", "api")
		wantWho(t, res.Who, model.SideSetup, "image")
	})
	t.Run("a ConfigMap that a webhook asks for", func(t *testing.T) {
		w := healthy("api")
		w.status, w.age = corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting("ContainerCreating", "")}}}, 10*time.Minute
		mount := event("api-abc12-x1", "FailedMount", `MountVolume.SetUp failed for volume "ca" : configmap "istio-ca-root-cert" not found`, 8)
		vol := corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "istio-ca-root-cert"}}}}
		res := diagnose(t, fake.NewSimpleClientset(append(adds(w, func(p *corev1.Pod) { p.Spec.Volumes = append(p.Spec.Volumes, vol) }), mount)...), "deployment", "api")
		wantTop(t, res, model.CatMissingConfig, "istio-ca-root-cert")
		wantWho(t, res.Who, model.SideSetup, "istio-ca-root-cert")
		w.spec.Volumes = []corev1.Volume{vol}
		res = diagnose(t, fake.NewSimpleClientset(append(adds(w, func(*corev1.Pod) {}), mount)...), "deployment", "api")
		wantWho(t, res.Who, model.SideWorkload, "istio-ca-root-cert")
	})
	t.Run("a pod that is refused because of a default", func(t *testing.T) {
		msg := `pods "api-abc12-" is forbidden: exceeded quota: team, requested: limits.memory=2Gi, used: limits.memory=7Gi, limited: limits.memory=8Gi`
		blocked := func(own corev1.ResourceList) *api.InvestigationResult {
			d := blockedDeployment(msg)
			d.Spec.Template.Spec.Containers = []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{Limits: own}}}
			return diagnose(t, fake.NewSimpleClientset(d), "deployment", d.Name)
		}
		res := blocked(nil)
		wantTop(t, res, model.CatCreateBlocked, "the workload sets no memory limit, so the number comes from a default")
		wantWho(t, res.Who, model.SideSetup, "quota")
		wantNext(t, res, "LimitRange", "deployment/")
		if res := blocked(amount(corev1.ResourceMemory, "2Gi")); strings.Contains(topHypothesis(res).Claim, "default") {
			t.Errorf("its own limit is no default: %s", topHypothesis(res).Claim)
		}
	})
}

// logging answers log requests by pod, and by "previous/<pod>" for the log before the
// last crash.
func logged(c *fake.Clientset, logs map[string]string) *fake.Clientset {
	c.PrependReactor("get", "pods/log", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, &runtime.Unknown{Raw: []byte("fake logs")}, nil
	})
	return c
}

package cli

import (
	"context"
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

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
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

// said diagnoses with a log for each container. The fake client does not say which pod
// is asked, only the namespace and the container.
func said(t *testing.T, objs []runtime.Object, logs map[string]string, kind, name string) *api.InvestigationResult {
	t.Helper()
	c := fake.NewSimpleClientset(objs...)
	c.PrependReactor("get", "pods/log", func(a k8stesting.Action) (bool, runtime.Object, error) {
		o := a.(k8stesting.GenericAction).GetValue().(*corev1.PodLogOptions)
		return true, &runtime.Unknown{Raw: []byte(logs[a.GetNamespace()+"/"+o.Container])}, nil
	})
	req := &api.InvestigationRequest{Target: model.ResourceRef{Kind: kind, Namespace: "prod", Name: name}, Window: api.Since(30 * time.Minute), Scope: api.ScopeOptions{Logs: true}}
	res, err := newEngine(k8scollect.New(c)).Investigate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	writeScenario(t, req, res)
	return res
}

// released adds an older ReplicaSet, so that the last rollout is the difference to it.
func released(objs []runtime.Object, before func(*corev1.PodSpec)) []runtime.Object {
	rs := objs[1].(*appsv1.ReplicaSet)
	rs.Annotations = map[string]string{"deployment.kubernetes.io/revision": "2"}
	rs.Labels = map[string]string{"pod-template-hash": "abc12"}
	old := rs.DeepCopy()
	old.Name, old.UID, old.CreationTimestamp = strings.Replace(rs.Name, "abc12", "old99", 1), "r-old", ago(20*time.Hour)
	old.Annotations["deployment.kubernetes.io/revision"], old.Labels["pod-template-hash"] = "1", "old99"
	before(&old.Spec.Template.Spec)
	return append(objs, old)
}

func release(v string) func(*corev1.PodSpec) {
	return func(s *corev1.PodSpec) { s.Containers[0].Env = []corev1.EnvVar{{Name: "RELEASE", Value: v}} }
}

func configured(w workload, path string, data map[string]string) (workload, *corev1.ConfigMap) {
	w.spec.Volumes = append(w.spec.Volumes, corev1.Volume{Name: "conf", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "settings"}}}})
	w.spec.Containers[0].VolumeMounts = append(w.spec.Containers[0].VolumeMounts, corev1.VolumeMount{Name: "conf", MountPath: path})
	return w, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "settings", Namespace: "prod"}, Data: data}
}

func TestConfigFileThatCannotBeRead(t *testing.T) {
	for name, tc := range map[string]struct{ path, file, line, key string }{
		"json":       {"/etc/app", "app.json", "fatal: load /etc/app/app.json: json: cannot unmarshal string into Go struct field Config.cacheTTL of type int", "app.json"},
		"nginx":      {"/etc/nginx/conf.d", "default.conf", `nginx: [emerg] unknown directive "proxy_pas" in /etc/nginx/conf.d/default.conf:7`, "default.conf"},
		"prometheus": {"/etc/prometheus", "prometheus.yml", `ts=2026 level=error msg="Error loading config" err="parsing YAML file /etc/prometheus/prometheus.yml: yaml: line 4: did not find expected key"`, "prometheus.yml"},
		"python":     {"/app/conf", "conf.toml", `tomllib.TOMLDecodeError: Invalid value (at line 3, column 9) in /app/conf/conf.toml`, "conf.toml"},
	} {
		t.Run(name, func(t *testing.T) {
			w, cm := configured(crashing("api"), tc.path, map[string]string{tc.file: "x", "other.txt": "y"})
			release("2")(&w.spec)
			res := said(t, append(released(adds(w, func(*corev1.Pod) {}), release("1")), cm), map[string]string{"prod/app": tc.line}, "deployment", "api")
			wantClaim(t, res, model.CatCrashLoop, "key "+tc.key+" of ConfigMap settings")
			wantWho(t, res.Who, model.SideWorkload, "ConfigMap settings")
			wantNext(t, res, "key "+tc.key, "ConfigMap settings", "deployment/api")
			notNext(t, res, "rollout")
			if strings.Contains(topHypothesis(res).Claim, "RELEASE") {
				t.Errorf("the release has no link to it: %s", topHypothesis(res).Claim)
			}
			if strings.Contains(topHypothesis(res).ClaimNoLog, tc.line) || !strings.Contains(topHypothesis(res).ClaimNoLog, "ConfigMap settings") {
				t.Errorf("without the log: %q", topHypothesis(res).ClaimNoLog)
			}
		})
	}
	t.Run("a file that the ConfigMap does not have", func(t *testing.T) {
		w, cm := configured(crashing("api"), "/etc/app", map[string]string{"app.yaml": "x"})
		res := said(t, append(adds(w, func(*corev1.Pod) {}), cm), map[string]string{"prod/app": "error: open /etc/app/app.json: no such file or directory"}, "deployment", "api")
		wantClaim(t, res, model.CatCrashLoop, "ConfigMap settings has no key app.json")
		wantWho(t, res.Who, model.SideWorkload, "ConfigMap settings")
		wantNext(t, res, "add app.json to ConfigMap settings")
	})
	t.Run("a file from a Secret", func(t *testing.T) {
		w := crashing("api")
		w.spec.Volumes = []corev1.Volume{{Name: "conf", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "login"}}}}
		w.spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "conf", MountPath: "/etc/login"}}
		c := adds(w, func(*corev1.Pod) {})
		res := said(t, c, map[string]string{"prod/app": "error parsing /etc/login/users.yaml: yaml: line 2: mapping values are not allowed"}, "deployment", "api")
		wantClaim(t, res, model.CatCrashLoop, "key users.yaml of Secret login")
		wantNext(t, res, "key users.yaml", "Secret login")
	})
	t.Run("the fault is not in the file", func(t *testing.T) {
		w, cm := configured(crashing("api"), "/etc/nginx", map[string]string{"nginx.conf": "x"})
		res := said(t, append(adds(w, func(*corev1.Pod) {}), cm), map[string]string{"prod/app": "nginx: [emerg] host not found in upstream \"api.example.com\" in /etc/nginx/nginx.conf:5"}, "deployment", "api")
		if strings.Contains(topHypothesis(res).Claim, "ConfigMap") || res.Who.Side == model.SideWorkload {
			t.Errorf("%s / %+v", topHypothesis(res).Claim, res.Who)
		}
		res = said(t, append(adds(w, func(*corev1.Pod) {}), cm), map[string]string{"prod/app": "loaded /etc/nginx/nginx.conf\nerror: dial tcp 10.0.0.9:5432: connection refused"}, "deployment", "api")
		if strings.Contains(topHypothesis(res).Claim, "ConfigMap") || res.Who.Side == model.SideWorkload {
			t.Errorf("%s / %+v", topHypothesis(res).Claim, res.Who)
		}
	})
}

func TestReadOnlyRoot(t *testing.T) {
	yes := true
	readOnly := func(s *corev1.PodSpec) {
		s.Containers[0].SecurityContext = &corev1.SecurityContext{ReadOnlyRootFilesystem: &yes}
	}
	line := map[string]string{"prod/app": "sh: can't create /var/mailer.pid: Read-only file system"}
	t.Run("after a rollout", func(t *testing.T) {
		w := crashing("mailer")
		readOnly(&w.spec)
		res := said(t, released(adds(w, func(*corev1.Pod) {}), func(s *corev1.PodSpec) { s.Containers[0].SecurityContext = nil }), line, "deployment", "mailer")
		wantClaim(t, res, model.CatCrashLoop, "readOnlyRootFilesystem")
		wantWho(t, res.Who, model.SideWorkload, "readOnlyRootFilesystem")
		wantNext(t, res, "/var/mailer.pid", "volume", "deployment/mailer")
	})
	t.Run("from the start", func(t *testing.T) {
		w := crashing("mailer")
		readOnly(&w.spec)
		res := said(t, adds(w, func(*corev1.Pod) {}), map[string]string{"prod/app": "OSError: [Errno 30] Read-only file system: '/app/cache/x'"}, "deployment", "mailer")
		wantWho(t, res.Who, model.SideWorkload, "readOnlyRootFilesystem")
		wantNext(t, res, "/app/cache/x", "deployment/mailer")
	})
	t.Run("a policy set it", func(t *testing.T) {
		res := said(t, adds(crashing("mailer"), func(p *corev1.Pod) { readOnly(&p.Spec) }), line, "deployment", "mailer")
		wantWho(t, res.Who, model.SideSetup, "readOnlyRootFilesystem")
	})
	t.Run("another user", func(t *testing.T) {
		w := crashing("mailer")
		w.spec.SecurityContext = &corev1.PodSecurityContext{RunAsUser: ptr(int64(1000))}
		res := said(t, released(adds(w, func(*corev1.Pod) {}), func(s *corev1.PodSpec) { s.SecurityContext = nil }), map[string]string{"prod/app": "error: open /data/app.db: permission denied"}, "deployment", "mailer")
		wantClaim(t, res, model.CatCrashLoop, "runAsUser")
		wantWho(t, res.Who, model.SideWorkload, "security context")
		wantNext(t, res, "/data/app.db", "deployment/mailer")
	})
	for name, change := range map[string]func(*workload){
		"the volume went read-only": func(w *workload) {
			readOnly(&w.spec)
			w.spec.Volumes = []corev1.Volume{{Name: "var", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "var"}}}}
			w.spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "var", MountPath: "/var"}}
		},
		"nothing asks for it": func(*workload) {},
	} {
		t.Run(name, func(t *testing.T) {
			w := crashing("mailer")
			change(&w)
			res := said(t, adds(w, func(*corev1.Pod) {}), line, "deployment", "mailer")
			wantWho(t, res.Who, model.SideUnclear, "")
		})
	}
}

func TestRolloutWithoutALink(t *testing.T) {
	crash := func(line string, now, before func(*corev1.PodSpec)) *api.InvestigationResult {
		w := crashing("api")
		now(&w.spec)
		return said(t, released(adds(w, func(*corev1.Pod) {}), before), map[string]string{"prod/app": line}, "deployment", "api")
	}
	env := func(name, v string) func(*corev1.PodSpec) {
		return func(s *corev1.PodSpec) { s.Containers[0].Env = []corev1.EnvVar{{Name: name, Value: v}} }
	}
	notNext(t, crash("error: licence file is damaged", release("2"), release("1")), "rollout")
	notNext(t, crash("", release("2"), release("1")), "rollout")
	notNext(t, crash("error: token signature does not match", env("THEME", "a"), env("THEME", "b")), "rollout")
	wantNext(t, crash("error: THEME is not a known value", env("THEME", "a"), env("THEME", "b")), "rollout", "env THEME", "deployment/api")
	image := func(v string) func(*corev1.PodSpec) {
		return func(s *corev1.PodSpec) { s.Containers[0].Image = "app:" + v }
	}
	wantNext(t, crash("error: licence file is damaged", image("2"), image("1")), "rollout", "app:1 to app:2")
}

// dnsPod is a pod of the cluster DNS.
func dnsPod(state corev1.ContainerState, ready bool) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "coredns-5d78c-x1", Namespace: "kube-system", Labels: map[string]string{"k8s-app": "kube-dns", "pod-template-hash": "5d78c"}, CreationTimestamp: ago(time.Hour),
		OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "coredns-5d78c", UID: "dns"}}},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "coredns"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "coredns", Ready: ready, RestartCount: 6, State: state}}}}
}

func TestProbeWithoutAMessage(t *testing.T) {
	quiet := event("rates-abc12-x1", "Unhealthy", "Readiness probe failed: ", 64)
	ask := func(line string, more ...runtime.Object) *api.InvestigationResult {
		w := notReady("rates", nil)
		release("2")(&w.spec)
		objs := append(released(adds(w, func(*corev1.Pod) {}), release("1")), quiet)
		return said(t, append(objs, more...), map[string]string{"prod/app": line, "kube-system/coredns": "/etc/coredns/Corefile:3 - Error during parsing: Unknown directive 'forwrd'"}, "deployment", "rates")
	}
	for line, target := range map[string]string{
		"rates: connect to partner 203.0.113.25:443 failed after 5s: i/o timeout":                         "203.0.113.25:443",
		`HTTPSConnectionPool(host='api.example.com', port=443): Max retries exceeded with url: /v1`:       "api.example.com:443",
		"curl: (28) Failed to connect to partner.example.com port 443 after 5000 ms: Timeout was reached": "partner.example.com:443",
		`connection to server at "db.example.com" (192.0.2.7), port 5432 failed: timeout expired`:         "db.example.com:5432",
	} {
		res := ask(line)
		wantTop(t, res, model.CatUpstream, target+" (outside of the cluster)")
		wantWho(t, res.Who, model.SideUnclear, "outside of the cluster")
		wantNext(t, res, "test the connection to "+target, "deployment/rates")
		notNext(t, res, "probe", "rollout")
		top := topHypothesis(res)
		if strings.Contains(top.Claim, "RELEASE") || top.ClaimNoLog == "" || strings.Contains(top.ClaimNoLog, target) {
			t.Errorf("claim %q, without the log %q", top.Claim, top.ClaimNoLog)
		}
	}
	t.Run("inside of the cluster", func(t *testing.T) {
		res := ask("dial tcp 10.0.0.5:5432: connect: connection refused")
		wantClaim(t, res, model.CatUpstream, "10.0.0.5:5432")
		wantWho(t, res.Who, model.SideUnclear, "")
		if strings.Contains(topHypothesis(res).Claim, "outside") {
			t.Error("a private address can be in the cluster")
		}
	})
	const lookup = "wget: bad address 'terms.suggest.svc.cluster.local:8080'\nsuggest: loading terms failed"
	t.Run("the cluster DNS is down", func(t *testing.T) {
		res := ask(lookup, dnsPod(waiting("CrashLoopBackOff", "back-off"), false))
		wantTop(t, res, model.CatDNS, "cannot resolve terms.suggest.svc.cluster.local, and the cluster DNS (deployment/coredns in kube-system) has no ready pods")
		wantClaim(t, res, model.CatDNS, "Unknown directive 'forwrd'")
		wantWho(t, res.Who, model.SidePlatform, "cluster DNS")
		wantNext(t, res, "deployment/coredns", "kubectl logs coredns-5d78c-x1 -n kube-system")
		if n := topHypothesis(res).ClaimNoLog; strings.Contains(n, "forwrd") || !strings.Contains(n, "deployment/coredns") {
			t.Errorf("without the log: %q", n)
		}
	})
	t.Run("the cluster DNS works", func(t *testing.T) {
		res := ask(lookup, dnsPod(running(true, time.Hour), true))
		wantTop(t, res, model.CatUpstream, "the name terms.suggest.svc.cluster.local cannot be resolved")
		wantWho(t, res.Who, model.SideUnclear, "")
		wantNext(t, res, "terms.suggest.svc.cluster.local")
	})
	t.Run("the cluster DNS is scaled to 0", func(t *testing.T) {
		zero := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: "kube-system", CreationTimestamp: ago(time.Hour)}, Spec: appsv1.DeploymentSpec{Replicas: ptr(int32(0))}}
		res := ask(lookup, zero)
		wantTop(t, res, model.CatDNS, "because it is scaled to 0")
		wantWho(t, res.Who, model.SidePlatform, "")
		wantNext(t, res, "scale deployment/coredns in kube-system up")
	})
	t.Run("a crash with the DNS down", func(t *testing.T) {
		res := said(t, append(adds(crashing("rates"), func(*corev1.Pod) {}), dnsPod(waiting("CrashLoopBackOff", "back-off"), false)),
			map[string]string{"prod/app": "Error: getaddrinfo EAI_AGAIN db"}, "deployment", "rates")
		wantTop(t, res, model.CatDNS, "cannot resolve db")
		wantWho(t, res.Who, model.SidePlatform, "")
	})
	t.Run("the DNS is down and the log names something else", func(t *testing.T) {
		res := said(t, append(adds(crashing("rates"), func(*corev1.Pod) {}), dnsPod(waiting("CrashLoopBackOff", "back-off"), false)),
			map[string]string{"prod/app": "fatal: SIGNING_KEY is not set"}, "deployment", "rates")
		wantWho(t, res.Who, model.SideWorkload, "SIGNING_KEY")
	})
	t.Run("the DNS cannot be read", func(t *testing.T) {
		w := notReady("rates", nil)
		c := fake.NewSimpleClientset(append(adds(w, func(*corev1.Pod) {}), quiet)...)
		refuse(c, func(_, _, ns string) bool { return ns == "kube-system" })
		c.PrependReactor("get", "pods/log", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, &runtime.Unknown{Raw: []byte("wget: bad address 'terms'")}, nil
		})
		res, err := newEngine(k8scollect.New(c)).Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "rates"}, Window: api.Since(time.Hour), Scope: api.ScopeOptions{Logs: true}})
		if err != nil {
			t.Fatal(err)
		}
		wantWho(t, res.Who, model.SideUnclear, "")
		if !strings.Contains(mustJSON(t, res.EvidenceGaps), "whether the cluster DNS runs") {
			t.Errorf("the refused read is not visible: %+v", res.EvidenceGaps)
		}
	})
	t.Run("it got through later", func(t *testing.T) {
		res := ask("dial tcp 10.0.0.5:5432: connect: connection refused\nconnected to the database\nserving")
		if top := topHypothesis(res); top != nil && top.Category == model.CatUpstream {
			t.Errorf("blamed for a call that worked: %s", top.Claim)
		}
	})
}

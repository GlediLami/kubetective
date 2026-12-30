package cli

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

// Jobs that wait for a queue, and workloads that a controller scaled to 0. Both
// are paused on purpose, so nobody should be told to start them by hand.

// extensions serves the custom resources of these tests. An API version that is
// not served answers 404, and a refused one 403, like a real API server.
type extensions struct {
	served  []string // "kueue.x-k8s.io/v1beta1"
	refused string   // resource
	objects []runtime.Object
}

func (e extensions) client() *dynfake.FakeDynamicClient {
	kinds := map[schema.GroupVersionResource]string{
		{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads"}:                  "WorkloadList",
		{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads"}:                  "WorkloadList",
		{Group: "keda.sh", Version: "v1alpha1", Resource: "scaledobjects"}:                    "ScaledObjectList",
		{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}: "CustomResourceDefinitionList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}:           "HTTPRouteList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:             "GatewayList",
		{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}:                   "CertificateList",
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, e.objects...)
	dyn.PrependReactor("list", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		gvr := a.GetResource()
		if gvr.Group != "kueue.x-k8s.io" && gvr.Group != "keda.sh" {
			return false, nil, nil
		}
		if e.refused == gvr.Resource {
			return true, nil, apierrors.NewForbidden(gvr.GroupResource(), "", nil)
		}
		for _, s := range e.served {
			if s == gvr.GroupVersion().String() {
				return false, nil, nil
			}
		}
		return true, nil, apierrors.NewNotFound(gvr.GroupResource(), "")
	})
	return dyn
}

func diagnoseWith(t *testing.T, c *fake.Clientset, e extensions, kind, name string) *api.InvestigationResult {
	t.Helper()
	for _, s := range e.served {
		c.Resources = append(c.Resources, &metav1.APIResourceList{GroupVersion: s})
	}
	req := &api.InvestigationRequest{Target: model.ResourceRef{Kind: kind, Namespace: "prod", Name: name}, Window: api.Since(30 * time.Minute)}
	res, err := newEngine(k8scollect.New(answerLogs(c)).WithDynamic(e.client())).Investigate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	writeScenario(t, req, res)
	return res
}

func advice(t *testing.T, res *api.InvestigationResult) string {
	t.Helper()
	if len(res.Recommendations) != 1 {
		t.Fatalf("recommendations = %+v", res.Recommendations)
	}
	return res.Recommendations[0].Action
}

func suspendedJob(change func(*batchv1.Job)) *batchv1.Job {
	yes := true
	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "train", Namespace: "prod", UID: "job-uid-1", CreationTimestamp: ago(time.Hour),
		Labels: map[string]string{"kueue.x-k8s.io/queue-name": "team-a"}}, Spec: batchv1.JobSpec{Suspend: &yes}}
	if change != nil {
		change(j)
	}
	return j
}

func kueueWorkload(version, name, uid string, active bool, conditions ...any) *unstructured.Unstructured {
	u := customObj("kueue.x-k8s.io/"+version, "Workload", "prod", name, map[string]any{
		"spec": map[string]any{"queueName": "team-a", "active": active}, "status": map[string]any{"conditions": conditions}})
	u.SetLabels(map[string]string{"kueue.x-k8s.io/job-uid": uid})
	return u
}

func cond(typ, status, reason, message string) any {
	return map[string]any{"type": typ, "status": status, "reason": reason, "message": message}
}

const (
	noQuota  = "couldn't assign flavors to pod set main: insufficient unused quota for cpu in flavor default-flavor, 4 more needed"
	byHand   = "set spec.suspend to false"
	scaleUp  = "scale deployment/prices up, if it is meant to run"
	resumes  = "until somebody resumes it"
	leaveJob = "Do not change spec.suspend"
)

func TestDiagnoseKueue(t *testing.T) {
	waits := cond("QuotaReserved", "False", "Pending", noQuota)
	for name, c := range map[string]struct {
		ext  extensions
		want []string
		gap  bool
		do   string
	}{
		"reason, new API": {ext: extensions{served: []string{"kueue.x-k8s.io/v1beta1", "kueue.x-k8s.io/v1beta2"}, objects: []runtime.Object{kueueWorkload("v1beta2", "w", "job-uid-1", true, waits)}},
			want: []string{"waits in the Kueue queue team-a", noQuota}},
		"reason, old API": {ext: extensions{served: []string{"kueue.x-k8s.io/v1beta1"}, objects: []runtime.Object{kueueWorkload("v1beta1", "w", "job-uid-1", true, waits)}},
			want: []string{"waits in the Kueue queue team-a", noQuota}},
		"workload of another job": {ext: extensions{served: []string{"kueue.x-k8s.io/v1beta2"}, objects: []runtime.Object{kueueWorkload("v1beta2", "w", "job-uid-2", true, waits)}},
			want: []string{"waits in the Kueue queue team-a"}},
		"no CRD":  {want: []string{"waits in the Kueue queue team-a"}},
		"refused": {ext: extensions{refused: "workloads"}, want: []string{"waits in the Kueue queue team-a"}, gap: true},
		"evicted": {ext: extensions{served: []string{"kueue.x-k8s.io/v1beta2"}, objects: []runtime.Object{kueueWorkload("v1beta2", "w", "job-uid-1", true,
			cond("QuotaReserved", "False", "Pending", noQuota), cond("Evicted", "True", "Preempted", "Preempted to accommodate a workload with a higher priority"))}},
			want: []string{"was stopped by Kueue", "waits in the queue team-a again", "Preempted to accommodate"}},
		"admission check": {ext: extensions{served: []string{"kueue.x-k8s.io/v1beta2"}, objects: []runtime.Object{kueueWorkload("v1beta2", "w", "job-uid-1", true,
			cond("QuotaReserved", "True", "QuotaReserved", "Quota reserved in ClusterQueue main"), cond("Admitted", "False", "UnsatisfiedAdmissionChecks", "The workload has not all checks ready"))}},
			want: []string{"has quota in the Kueue queue team-a and waits for an admission check", "not all checks ready"}},
		"deactivated": {ext: extensions{served: []string{"kueue.x-k8s.io/v1beta2"}, objects: []runtime.Object{kueueWorkload("v1beta2", "w", "job-uid-1", false,
			cond("Evicted", "True", "DeactivatedDueToRequeuingLimitExceeded", "exceeding the maximum number of re-queuing retries"))}},
			want: []string{"is deactivated in the Kueue queue team-a, so Kueue does not start it", "maximum number of re-queuing retries"}, do: "spec.active"},
		"admitted": {ext: extensions{served: []string{"kueue.x-k8s.io/v1beta2"}, objects: []runtime.Object{kueueWorkload("v1beta2", "w", "job-uid-1", true,
			cond("QuotaReserved", "True", "QuotaReserved", ""), cond("Admitted", "True", "Admitted", ""))}},
			want: []string{"queue team-a has admitted it"}},
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseWith(t, fake.NewSimpleClientset(suspendedJob(nil)), c.ext, "job", "train")
			claim := topHypothesis(res).Claim
			for _, w := range c.want {
				wantTop(t, res, model.CatSuspended, w)
			}
			if strings.Contains(claim, resumes) {
				t.Errorf("claim %q", claim)
			}
			do := advice(t, res)
			if strings.Contains(do, byHand) || !strings.Contains(do, leaveJob) || !strings.Contains(do, c.do) {
				t.Errorf("advice %q", do)
			}
			if got := len(res.EvidenceGaps) == 1 && strings.Contains(res.EvidenceGaps[0].Description, "workloads.kueue.x-k8s.io"); got != c.gap || len(res.EvidenceGaps) > 1 {
				t.Errorf("gaps = %+v", res.EvidenceGaps)
			}
		})
	}
}

// Waiting does not help here. The texts are those of Kueue 0.8 to 0.21. Before
// 0.20 the reason was Inadmissible or Pending for everything.
func TestDiagnoseQueueThatNeverAdmits(t *testing.T) {
	const (
		create  = "create the queue that the cause names"
		correct = "correct what the cause names"
		lower   = "lower the request of job/train, or raise the quota"
		wait    = "wait for the queue"
		tooBig  = "couldn't assign flavors to pod set main: insufficient quota for cpu in flavor default, previously considered podsets requests (0) + current podset request (500m) > maximum capacity (100m)"
	)
	evicted := cond("Evicted", "True", "Preempted", "Preempted to accommodate a workload")
	for name, c := range map[string]struct {
		reason, message string
		more            []any
		do              string
	}{
		"no LocalQueue":                   {"Misconfigured", "LocalQueue nope doesn't exist", nil, create},
		"no LocalQueue, old":              {"Inadmissible", "LocalQueue nope doesn't exist", nil, create},
		"no ClusterQueue, old":            {"Inadmissible", "ClusterQueue main doesn't exist", nil, create},
		"no ClusterQueue, scheduler":      {"Pending", "ClusterQueue main not found", nil, create},
		"LocalQueue goes away":            {"Misconfigured", "LocalQueue nope is terminating or missing", nil, create},
		"another setting":                 {"Misconfigured", "Workload namespace doesn't match ClusterQueue selector", nil, correct},
		"another setting, old":            {"Pending", "Workload namespace doesn't match ClusterQueue selector", nil, correct},
		"too big":                         {"ExceedsMaxQuota", tooBig, nil, lower},
		"too big, old":                    {"Pending", "couldn't assign flavors to pod set main: insufficient quota for cpu in flavor default, request > maximum capacity (500m > 100m)", nil, lower},
		"too big, 0.8":                    {"Pending", "couldn't assign flavors to pod set main: insufficient quota for cpu in flavor default in ClusterQueue", nil, lower},
		"queue is gone after an eviction": {"Misconfigured", "LocalQueue nope doesn't exist", []any{evicted}, create},

		"waits":                 {"WaitingForQuota", noQuota, nil, wait},
		"waits, old":            {"Pending", noQuota, nil, wait},
		"another flavor can do": {"Pending", "couldn't assign flavors to pod set main: insufficient quota for cpu in flavor small, request > maximum capacity (2 > 1), insufficient unused quota for cpu in flavor large, 1 more needed", nil, wait},
		"stopped by a person":   {"Suspended", "LocalQueue nope is stopped", nil, wait},
		"stopped, old":          {"Inadmissible", "ClusterQueue main is stopped", nil, wait},
		"evicted":               {"Pending", noQuota, []any{evicted}, wait},
	} {
		t.Run(name, func(t *testing.T) {
			w := kueueWorkload("v1beta2", "w", "job-uid-1", true, append([]any{cond("QuotaReserved", "False", c.reason, c.message)}, c.more...)...)
			res := diagnoseWith(t, fake.NewSimpleClientset(suspendedJob(nil)), extensions{served: []string{"kueue.x-k8s.io/v1beta2"}, objects: []runtime.Object{w}}, "job", "train")
			never := c.do != wait
			if never {
				wantTop(t, res, model.CatSuspended, c.message)
			}
			if got := strings.Contains(topHypothesis(res).Claim, "waiting does not help"); got != never {
				t.Errorf("claim %q", topHypothesis(res).Claim)
			}
			if want := map[bool]model.Severity{true: model.SevHigh, false: model.SevWarning}[never]; res.Incident.Severity != want {
				t.Errorf("severity %s", res.Incident.Severity)
			}
			if do := advice(t, res); !strings.HasPrefix(do, c.do) || strings.Contains(do, byHand) {
				t.Errorf("advice %q", do)
			}
		})
	}
}

// One refused right is one line, and it says what to do without the answer.
func TestPausedGapText(t *testing.T) {
	job := diagnoseWith(t, fake.NewSimpleClientset(suspendedJob(nil)), extensions{refused: "workloads"}, "job", "train")
	zero := int32(0)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "prices", Namespace: "prod"}, Spec: appsv1.DeploymentSpec{Replicas: &zero}}
	keda := diagnoseWith(t, fake.NewSimpleClientset(dep), extensions{served: []string{"keda.sh/v1alpha1"}, refused: "scaledobjects"}, "deployment", "prices")
	for want, res := range map[string]*api.InvestigationResult{
		"no permission to read workloads.kueue.x-k8s.io. Not checked: what the Job waits for in the queue. Its label only names the queue":                          job,
		"no permission to read scaledobjects.keda.sh. Not checked: whether KEDA scaled the workload to 0 on purpose. Check its ScaledObject before you scale it up": keda,
	} {
		if g := res.EvidenceGaps; len(g) != 1 || g[0].Category != model.GapPermission || g[0].Description != want {
			t.Errorf("gaps = %+v, want %q", g, want)
		}
	}
}

func TestDiagnoseSuspendedWithoutAQueue(t *testing.T) {
	refusing := extensions{refused: "workloads"}
	for name, change := range map[string]func(*batchv1.Job){
		"no label":            func(j *batchv1.Job) { j.Labels = nil },
		"unrelated label":     func(j *batchv1.Job) { j.Labels = map[string]string{"queue-name": "team-a"} },
		"built-in controller": func(j *batchv1.Job) { by := "kubernetes.io/job-controller"; j.Labels, j.Spec.ManagedBy = nil, &by },
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseWith(t, fake.NewSimpleClientset(suspendedJob(change)), refusing, "job", "train")
			wantTop(t, res, model.CatSuspended, resumes)
			if do := advice(t, res); !strings.Contains(do, byHand) {
				t.Errorf("advice %q", do)
			}
			if len(res.EvidenceGaps) != 0 {
				t.Errorf("Kueue has nothing to do with it: %+v", res.EvidenceGaps)
			}
		})
	}
	// A CronJob is suspended by a person. The queue is for the Jobs it makes.
	yes := true
	cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "prod", Labels: map[string]string{"kueue.x-k8s.io/queue-name": "team-a"}}, Spec: batchv1.CronJobSpec{Suspend: &yes}}
	res := diagnoseWith(t, fake.NewSimpleClientset(cj), refusing, "cronjob", "nightly")
	wantTop(t, res, model.CatSuspended, resumes)
	if do := advice(t, res); !strings.Contains(do, byHand) {
		t.Errorf("advice %q", do)
	}
	// A Job in a queue that runs is not waiting.
	quiet(t, diagnoseWith(t, fake.NewSimpleClientset(suspendedJob(func(j *batchv1.Job) { j.Spec.Suspend = nil })), refusing, "job", "train"))
}

func TestDiagnoseSuspendedManagedBy(t *testing.T) {
	res := diagnose(t, fake.NewSimpleClientset(suspendedJob(func(j *batchv1.Job) { by := "example.com/batcher"; j.Labels, j.Spec.ManagedBy = nil, &by })), "job", "train")
	wantTop(t, res, model.CatSuspended, "example.com/batcher decides when it runs")
	if do := advice(t, res); strings.Contains(do, byHand) || !strings.Contains(do, leaveJob) {
		t.Errorf("advice %q", do)
	}
}

// The child Job of a JobSet is resumed by the JobSet, for example when Kueue
// admits it. The Job of a CronJob has a controller too, and that never resumes it.
func TestDiagnoseSuspendedWithAController(t *testing.T) {
	owned := func(apiVersion, kind string) *api.InvestigationResult {
		yes := true
		return diagnoseWith(t, fake.NewSimpleClientset(suspendedJob(func(j *batchv1.Job) {
			j.Labels = nil
			j.OwnerReferences = []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: "nightly", UID: "o", Controller: &yes}}
		})), extensions{}, "job", "train")
	}
	res := owned("jobset.x-k8s.io/v1alpha2", "JobSet")
	wantTop(t, res, model.CatSuspended, "its controller JobSet nightly decides when it runs")
	if do := advice(t, res); strings.Contains(do, byHand) || !strings.Contains(do, leaveJob) || !strings.Contains(do, "kubectl describe jobset.jobset.x-k8s.io nightly -n prod") {
		t.Errorf("advice %q", do)
	}
	res = owned("batch/v1", "CronJob")
	wantTop(t, res, model.CatSuspended, resumes)
	if do := advice(t, res); !strings.Contains(do, byHand) {
		t.Errorf("advice %q", do)
	}
}

// KEDA scales to 0 when there is no work, and takes back what a person changes.
func TestDiagnoseKedaWithoutWork(t *testing.T) {
	for name, c := range map[string]struct {
		spec        map[string]any
		active      string
		annotations map[string]string
		idle        bool
	}{
		"no work":               {map[string]any{"minReplicaCount": int64(0)}, "False", nil, true},
		"no work, by default":   {nil, "False", nil, true},
		"idle count":            {map[string]any{"minReplicaCount": int64(2), "idleReplicaCount": int64(0)}, "False", nil, true},
		"active":                {nil, "True", nil, false},
		"not known":             {nil, "Unknown", nil, false},
		"no condition":          {nil, "", nil, false},
		"never goes to 0":       {map[string]any{"minReplicaCount": int64(1)}, "False", nil, false},
		"KEDA does nothing now": {nil, "False", map[string]string{"autoscaling.keda.sh/paused": "true"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			spec := map[string]any{"scaleTargetRef": map[string]any{"name": "prices"}}
			for k, v := range c.spec {
				spec[k] = v
			}
			body := map[string]any{"spec": spec}
			if c.active != "" {
				body["status"] = map[string]any{"conditions": []any{cond("Active", c.active, "ScalerNotActive", "Scaling is not performed because triggers are not active")}}
			}
			so := customObj("keda.sh/v1alpha1", "ScaledObject", "prod", "so", body)
			so.SetAnnotations(c.annotations)
			ext := extensions{served: []string{"keda.sh/v1alpha1"}, objects: []runtime.Object{so}}
			for target, cat := range map[string]model.HypothesisCategory{"service/prices": model.CatScaledDown, "deployment/shop": model.CatUpstream} {
				kind, name, _ := strings.Cut(target, "/")
				res := diagnoseWith(t, shopAndPrices(atZero(0, nil)), ext, kind, name)
				wantTop(t, res, cat, "because deployment/prices is scaled to 0")
				if got := strings.Contains(topHypothesis(res).Claim, "KEDA did that, because none of its triggers is active"); got != c.idle {
					t.Errorf("claim %q", topHypothesis(res).Claim)
				}
				if got := strings.Contains(advice(t, res), "check the trigger of its ScaledObject"); got != c.idle {
					t.Errorf("advice %q", advice(t, res))
				}
			}
			// Nothing is wrong with a workload that waits for work, and the report
			// says why it runs no pods.
			res := diagnoseWith(t, shopAndPrices(atZero(0, nil)), ext, "deployment", "prices")
			quiet(t, res)
			who := "No mark shows who set that"
			if c.idle {
				who = "KEDA did that, because none of its triggers is active"
			}
			wantNote(t, res, "deployment/prod/prices has 0 replicas, so it runs no pods. "+who)
		})
	}
}

const watchdogMark = "dependency-watchdog.gardener.cloud/meltdown-protection-active"

func atZero(replicas int32, annotations map[string]string) *appsv1.Deployment {
	labels := map[string]string{"app": "prices"}
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "prices", Namespace: "prod", Annotations: annotations, CreationTimestamp: ago(time.Hour)},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}}}}
}

// shopAndPrices is a service without pods, and a workload that calls it.
func shopAndPrices(d *appsv1.Deployment) *fake.Clientset {
	return cluster([]runtime.Object{d, event("shop-abc12-x1", "Unhealthy", "Readiness probe failed: ", 9),
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "prices", Namespace: "prod", CreationTimestamp: ago(time.Hour)}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "prices"}, Ports: []corev1.ServicePort{{Port: 80}}}}},
		notReady("shop", []string{"wget", "-q", "http://prices/x"}))
}

func scaledObject(target string, annotations map[string]string) *unstructured.Unstructured {
	u := customObj("keda.sh/v1alpha1", "ScaledObject", "prod", "so", map[string]any{"spec": map[string]any{"scaleTargetRef": map[string]any{"name": target}}})
	u.SetAnnotations(annotations)
	return u
}

func TestDiagnoseScaledToZeroOnPurpose(t *testing.T) {
	keda := func(target string, annotations map[string]string) extensions {
		return extensions{served: []string{"keda.sh/v1alpha1"}, objects: []runtime.Object{scaledObject(target, annotations)}}
	}
	paused := map[string]string{"autoscaling.keda.sh/paused-replicas": "0"}
	for name, c := range map[string]struct {
		annotations map[string]string
		ext         extensions
		tool        string // "" when nobody marked it
		gap         bool
	}{
		"dependency-watchdog": {annotations: map[string]string{watchdogMark: ""}, tool: "dependency-watchdog"},
		"downscaler":          {annotations: map[string]string{"downscaler/original-replicas": "3"}, tool: "kube-downscaler"},
		"keda":                {ext: keda("prices", paused), tool: "KEDA"},

		"no marker": {},
		// The watchdog leaves this one behind after it has scaled up again.
		"old watchdog annotation": {annotations: map[string]string{"dependency-watchdog.gardener.cloud/replicas": "2"}},
		"keda, other workload":    {ext: keda("orders", paused)},
		"keda, held at 2":         {ext: keda("prices", map[string]string{"autoscaling.keda.sh/paused-replicas": "2"})},
		"keda, not paused":        {ext: keda("prices", nil)},
		"keda, refused":           {ext: extensions{served: []string{"keda.sh/v1alpha1"}, refused: "scaledobjects"}, gap: true},
		"no keda, refused":        {ext: extensions{refused: "scaledobjects"}},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(kind, target string) *api.InvestigationResult {
				res := diagnoseWith(t, shopAndPrices(atZero(0, c.annotations)), c.ext, kind, target)
				if got := len(res.EvidenceGaps) == 1 && strings.Contains(res.EvidenceGaps[0].Description, "scaledobjects.keda.sh"); got != c.gap || len(res.EvidenceGaps) > 1 {
					t.Errorf("%s: gaps = %+v", kind, res.EvidenceGaps)
				}
				return res
			}
			service, caller, direct := run("service", "prices"), run("deployment", "shop"), run("deployment", "prices")
			wantTop(t, service, model.CatScaledDown, "because deployment/prices is scaled to 0")
			wantTop(t, caller, model.CatUpstream, "because deployment/prices is scaled to 0")
			if c.tool == "" {
				quiet(t, direct)
				if do := advice(t, service); do != scaleUp {
					t.Errorf("advice %q", do)
				}
				for _, res := range []*api.InvestigationResult{service, caller} {
					if claim := topHypothesis(res).Claim; strings.Contains(claim, "on purpose") {
						t.Errorf("claim %q", claim)
					}
				}
				return
			}
			wantTop(t, direct, model.CatScaledDown, "is scaled to 0")
			for _, res := range []*api.InvestigationResult{service, caller, direct} {
				if claim := topHypothesis(res).Claim; !strings.Contains(claim, c.tool+" did that on purpose") {
					t.Errorf("claim %q", claim)
				}
				if do := advice(t, res); !strings.Contains(do, "do not scale it up by hand") {
					t.Errorf("advice %q", do)
				}
			}
		})
	}
	// The mark says nothing about a workload that has replicas.
	up := atZero(1, map[string]string{watchdogMark: ""})
	up.Status = appsv1.DeploymentStatus{Replicas: 1, AvailableReplicas: 1}
	quiet(t, diagnose(t, shopAndPrices(up), "deployment", "prices"))
}

// wantNote checks that every output says it, and that none calls it a fault.
func wantNote(t *testing.T, res *api.InvestigationResult, want string) {
	t.Helper()
	if !strings.HasPrefix(res.Incident.Note, want) || res.Incident.Severity != model.SevInfo || len(res.Findings) != 0 {
		t.Errorf("note %q, severity %s, findings %+v", res.Incident.Note, res.Incident.Severity, res.Findings)
	}
	var text, md bytes.Buffer
	if err := errors.Join(renderText(&text, res, nil), report.Markdown(&md, res)); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]string{"text": text.String(), "markdown": md.String(), "reply": report.Plain(res)} {
		if !strings.Contains(s, want) || strings.Contains(s, "ROOT CAUSE") {
			t.Errorf("%s:\n%s", name, s)
		}
	}
}

func TestAtZeroIsANote(t *testing.T) {
	zero := int32(0)
	db := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"}, Spec: appsv1.StatefulSetSpec{Replicas: &zero}}
	wantNote(t, diagnose(t, fake.NewSimpleClientset(db), "statefulset", "db"), "statefulset/prod/db has 0 replicas")

	up := atZero(1, nil)
	up.Status = appsv1.DeploymentStatus{Replicas: 1, AvailableReplicas: 1}
	if n := diagnose(t, shopAndPrices(up), "deployment", "prices").Incident.Note; n != "" {
		t.Errorf("it has a replica: %q", n)
	}
	// The pods of the old size are still there.
	down := atZero(0, nil)
	down.Status.Replicas = 1
	if n := diagnose(t, shopAndPrices(down), "deployment", "prices").Incident.Note; n != "" {
		t.Errorf("a pod is left: %q", n)
	}
	// It is about the target, not about another workload.
	if n := diagnose(t, shopAndPrices(atZero(0, nil)), "service", "prices").Incident.Note; n != "" {
		t.Errorf("the cause says it already: %q", n)
	}
}

// A Job that its queue can never admit runs never, and no pod shows it. One that
// waits its turn, or that a person suspended, is where it should be.
func TestScanFindsJobsThatNeverStart(t *testing.T) {
	queued := func(name string, change func(*batchv1.Job)) *batchv1.Job {
		return suspendedJob(func(j *batchv1.Job) {
			j.Name, j.UID = name, types.UID(name)
			if change != nil {
				change(j)
			}
		})
	}
	never := func(uid string) runtime.Object {
		return kueueWorkload("v1beta2", "w-"+uid, uid, true, cond("QuotaReserved", "False", "Misconfigured", "LocalQueue nope doesn't exist"))
	}
	run := func(ext extensions, jobs ...runtime.Object) *scan.Result {
		c := fake.NewSimpleClientset(jobs...)
		for _, s := range ext.served {
			c.Resources = append(c.Resources, &metav1.APIResourceList{GroupVersion: s})
		}
		dyn := ext.client()
		res, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(answerLogs(c)).WithDynamic(dyn)), scan.Options{Dynamic: dyn, Since: 30 * time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	jobs := []runtime.Object{
		queued("lost", nil), queued("waits", nil), queued("no-workload", nil),
		queued("by-hand", func(j *batchv1.Job) { j.Labels = nil }),
		queued("new", func(j *batchv1.Job) { j.CreationTimestamp = ago(time.Second) }),
		queued("runs", func(j *batchv1.Job) { j.Spec.Suspend = nil }),
	}
	kueue := []string{"kueue.x-k8s.io/v1beta2"}
	res := run(extensions{served: kueue, objects: []runtime.Object{never("lost"), never("by-hand"), never("new"), never("runs"),
		kueueWorkload("v1beta2", "w", "waits", true, cond("QuotaReserved", "False", "Pending", noQuota))}}, jobs...)
	if len(res.Items) != 1 || res.Items[0].Target.String() != "job/prod/lost" || res.Items[0].Severity != model.SevHigh || !strings.Contains(res.Items[0].Cause, "LocalQueue nope doesn't exist") || len(res.Unchecked) != 0 {
		t.Errorf("scan = %+v, unchecked %v", res.Items, res.Unchecked)
	}

	const workloads = "workloads.kueue.x-k8s.io"
	if res := run(extensions{refused: "workloads"}, jobs...); len(res.Items) != 0 || !slices.Contains(res.Unchecked, workloads) {
		t.Errorf("refused: %+v, unchecked %v", res.Items, res.Unchecked)
	}
	// Without a Job in a queue nobody needs that right.
	if res := run(extensions{refused: "workloads"}, jobs[3]); len(res.Unchecked) != 0 {
		t.Errorf("unchecked %v", res.Unchecked)
	}
	// Workloads at 0 are no problem either.
	if res := run(extensions{}, atZero(0, nil)); len(res.Items) != 0 {
		t.Errorf("at 0: %+v", res.Items)
	}
}

// The scenarios of the same names are recorded from this test.
func TestPausedScenarios(t *testing.T) {
	t.Run("suspended-kueue", func(t *testing.T) {
		w := kueueWorkload("v1beta2", "job-train-1a2b3", "job-uid-1", true, cond("QuotaReserved", "False", "Pending", noQuota))
		res := diagnoseWith(t, fake.NewSimpleClientset(suspendedJob(nil)), extensions{served: []string{"kueue.x-k8s.io/v1beta2"}, objects: []runtime.Object{w}}, "job", "train")
		wantTop(t, res, model.CatSuspended, noQuota)
	})
	t.Run("scaled-to-zero-on-purpose", func(t *testing.T) {
		res := diagnoseWith(t, shopAndPrices(atZero(0, map[string]string{watchdogMark: ""})), extensions{}, "service", "prices")
		wantTop(t, res, model.CatScaledDown, "dependency-watchdog did that on purpose")
	})
}

// A StatefulSet carries the same marks.
func TestDiagnoseStatefulSetScaledToZeroOnPurpose(t *testing.T) {
	zero := int32(0)
	set := func(annotations map[string]string) *fake.Clientset {
		return fake.NewSimpleClientset(&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", Annotations: annotations}, Spec: appsv1.StatefulSetSpec{Replicas: &zero}})
	}
	wantTop(t, diagnose(t, set(map[string]string{watchdogMark: ""}), "statefulset", "db"), model.CatScaledDown, "dependency-watchdog did that on purpose")
	quiet(t, diagnose(t, set(nil), "statefulset", "db"))
}

// A copy without names must not keep the queue or the controller, and it must
// still give the same verdict.
func TestPausedRecordsWithoutNames(t *testing.T) {
	obs := []model.Observation{{ID: "1", Kind: "job.state", Resource: model.ResourceRef{Kind: "job", Namespace: "prod", Name: "train"},
		Payload: map[string]any{"suspended": true, "queue": "team-secret", "queue_state": "evicted", "queue_message": "ClusterQueue secret-bank-ml is inactive", "managed_by": "corp.example/batcher"}},
		{ID: "2", Kind: "deployment.state", Resource: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "keda"},
			Payload: map[string]any{"scaled_down_by": "KEDA"}}}
	inc, _ := redact.New(redact.Options{}).Incident(&model.Incident{Meta: record.BuildIncident("x", &api.InvestigationRequest{}, &api.InvestigationResult{Incident: &model.IncidentSummary{}}, "c").Meta, Observations: obs})
	p := inc.Observations[0].Payload
	for _, k := range []string{"queue", "queue_message", "managed_by"} {
		if s, _ := p[k].(string); s == "" || strings.Contains(s, "secret") || strings.Contains(s, "corp") {
			t.Errorf("%s = %q", k, s)
		}
	}
	if kept, _ := redact.New(redact.Options{KeepMessages: true}).Incident(&model.Incident{Observations: obs}); !strings.Contains(kept.Observations[0].Payload["queue_message"].(string), "is inactive") {
		t.Error("--keep-messages lost the message")
	}
	if p["queue_state"] != "evicted" || inc.Observations[1].Payload["scaled_down_by"] != "KEDA" {
		t.Errorf("payloads = %+v", inc.Observations)
	}
}

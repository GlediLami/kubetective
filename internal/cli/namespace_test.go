package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	gitopscollect "github.com/GlediLami/kubetective/internal/collect/gitops"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/diag"
	"github.com/GlediLami/kubetective/internal/engine"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

// A developer who may read one namespace, or less.

type reactive interface {
	PrependReactor(verb, resource string, r k8stesting.ReactionFunc)
}

// refuse answers Forbidden to the reads that no returns true for.
func refuse(c reactive, no func(verb, resource, ns string) bool) {
	c.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		r := a.GetResource().Resource
		if s := a.GetSubresource(); s != "" {
			r += "/" + s
		}
		if r == "resource" || !no(a.GetVerb(), r, a.GetNamespace()) {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: a.GetResource().Group, Resource: r}, "", errors.New("no such role"))
	})
}

func kinds(names ...string) func(string, string, string) bool {
	return func(_, r, _ string) bool { return slices.Contains(names, r) }
}

// outside is everything but one namespace.
func outside(ns string) func(string, string, string) bool {
	return func(_, r, in string) bool { return in != ns && r != "namespaces" }
}

func look(t *testing.T, c *fake.Clientset, kind, name string) *api.InvestigationResult {
	t.Helper()
	// Not answerLogs: it would come before the refusals of the test.
	res, err := newEngine(k8scollect.New(c)).Investigate(context.Background(), &api.InvestigationRequest{
		Target: model.ResourceRef{Kind: kind, Namespace: "prod", Name: name}, Window: api.Since(30 * time.Minute), Scope: api.ScopeOptions{Logs: true}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// up is a cluster with workloads whose Deployments count their pod.
func up(t *testing.T, ws ...workload) *fake.Clientset {
	t.Helper()
	c := cluster(nil, ws...)
	for _, w := range ws {
		d, err := c.AppsV1().Deployments("prod").Get(context.Background(), w.name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		d.Status.Replicas, d.Status.AvailableReplicas = 1, 1
		if _, err := c.AppsV1().Deployments("prod").Update(context.Background(), d, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func gapTexts(res *api.InvestigationResult) string {
	var out []string
	for _, g := range res.EvidenceGaps {
		out = append(out, "["+g.Category+"] "+g.Description)
	}
	return strings.Join(out, "\n")
}

func TestRefusedReadsAreGaps(t *testing.T) {
	broken, fine := brokenImage("web"), healthy("web")
	broken.spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}}}
	broken.spec.Volumes = []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}}
	fine.spec.Containers[0].EnvFrom = broken.spec.Containers[0].EnvFrom
	for _, tc := range []struct {
		refused       string
		broken, fine  bool // whether the gap shows for a broken and for a healthy workload
		statusHealthy string
	}{
		{"nodes", true, true, "INVESTIGATED"},
		{"events", true, true, "INVESTIGATED"},
		{"services", true, true, "INVESTIGATED"},
		{"endpoints", true, true, "INVESTIGATED"},
		{"replicasets", true, true, "INVESTIGATED"},
		{"horizontalpodautoscalers", true, true, "INVESTIGATED"},
		{"ingresses", true, true, "INVESTIGATED"},
		{"persistentvolumeclaims", true, false, "INVESTIGATED"},
		// These can only explain a failure.
		{"pods/log", true, false, "INVESTIGATED"},
		{"configmaps", true, false, "INVESTIGATED"},
		{"networkpolicies", true, false, "INVESTIGATED"},
		// Nothing but these says anything about the target.
		{"pods", true, true, model.StatusNoData},
		{"deployments", true, true, model.StatusNoData},
	} {
		t.Run(tc.refused, func(t *testing.T) {
			for _, w := range []struct {
				workload
				want bool
			}{{broken, tc.broken}, {fine, tc.fine}} {
				c := up(t, w.workload)
				refuse(c, kinds(tc.refused))
				res := look(t, c, "deployment", "web")
				got := 0
				for _, g := range res.EvidenceGaps {
					if g.Expected == tc.refused && g.Category == model.GapPermission {
						got++
					} else {
						t.Errorf("unexpected gap: %+v", g)
					}
				}
				if (got == 1) != w.want || got > 1 {
					t.Errorf("%d gap(s) for %s, want one: %v\n%s", got, w.status.Phase, w.want, gapTexts(res))
				}
				if w.status.Phase == corev1.PodRunning {
					if len(res.Hypotheses) > 0 || res.Incident.Status != tc.statusHealthy {
						t.Errorf("healthy workload: %s %+v", res.Incident.Status, res.Hypotheses)
					}
				} else if tc.statusHealthy != model.StatusNoData {
					wantTop(t, res, model.CatImage, "")
				}
			}
		})
	}
}

// Everything outside of the namespace is refused, which is what a developer has.
func TestOneNamespaceIsEnough(t *testing.T) {
	c := cluster(nil, brokenImage("web"), brokenImage("api"))
	refuse(c, outside("prod"))
	res := look(t, c, "deployment", "web")
	wantTop(t, res, model.CatImage, "")
	if g := gapTexts(res); g != "[permission] no permission to read nodes. Not checked: node causes" {
		t.Errorf("gaps = %s", g)
	}
	// The DNS check only matters when something points at DNS.
	c = cluster([]runtime.Object{event("web-abc12-x1", "BackOff", "lookup db: no such host", 2)}, brokenImage("web"))
	refuse(c, outside("prod"))
	if g := gapTexts(look(t, c, "deployment", "web")); !strings.Contains(g, "deployments in kube-system. Not checked: whether the cluster DNS runs") {
		t.Errorf("gaps = %s", g)
	}
}

func TestReplayKeepsTheGaps(t *testing.T) {
	c := up(t, healthy("web"))
	refuse(c, kinds("nodes", "pods"))
	res := look(t, c, "deployment", "web")
	target := model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "web"}
	again, err := newEngine(record.NewReplayCollector(res.Observations)).Investigate(context.Background(), &api.InvestigationRequest{Target: target})
	if err != nil || gapTexts(again) != gapTexts(res) || again.Incident.Status != model.StatusNoData {
		t.Errorf("replay = %s %s, %v", again.Incident.Status, gapTexts(again), err)
	}
	for _, e := range res.Timeline {
		if e.Observation.Kind == "read.failed" {
			t.Error("a refused read is no event of the incident")
		}
	}
}

// Without the right to read them, a default of zero would blame something.
func TestRefusedReadsBlameNobody(t *testing.T) {
	caller := brokenImage("web")
	caller.spec.Containers[0].Env = []corev1.EnvVar{{Name: "DB_URL", Value: "http://db:8080"}}
	db := healthy("db")
	db.status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	for name, no := range map[string][]string{"endpoints": {"endpoints"}, "endpoints and pods": {"endpoints", "pods"}, "pods": {"pods"}} {
		c := cluster(nil, caller, db)
		refuse(c, func(verb, r, _ string) bool { return slices.Contains(no, r) && (r != "pods" || verb == "list") })
		for _, target := range [][2]string{{"service", "db"}, {"pod", "web-abc12-x1"}} {
			for _, h := range look(t, c, target[0], target[1]).Hypotheses {
				if h.Category == model.CatService || h.Category == model.CatUpstream || h.Category == model.CatScaledDown {
					t.Errorf("%s refused, %s: blamed %q", name, target[1], h.Claim)
				}
			}
		}
	}
	// And a service whose pods are down is still found without endpoints.
	c := cluster(nil, brokenImage("db"))
	refuse(c, kinds("endpoints"))
	found := false
	for _, o := range look(t, c, "service", "db").Observations {
		found = found || o.Kind == "service.state" && o.Payload["ready_endpoints"] == 0 && o.Payload["total_endpoints"] == 1
	}
	if !found {
		t.Error("the pods behind the service were not counted")
	}
}

// A policy that lets a labeled namespace in must not be blamed when the labels
// of the namespace cannot be read.
func TestUnknownNamespaceLabelsBlameNoPolicy(t *testing.T) {
	policy := &netv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "db-in", Namespace: "prod"}, Spec: netv1.NetworkPolicySpec{
		PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "db"}},
		Ingress:     []netv1.NetworkPolicyIngressRule{{From: []netv1.NetworkPolicyPeer{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "a"}}}}}},
	}}
	caller := notReady("web", []string{"nc", "-z", "db", "8080"})
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod", Labels: map[string]string{"team": "b"}}}
	blames := func(no ...string) bool {
		c := cluster([]runtime.Object{policy, ns}, caller, healthy("db"))
		refuse(c, kinds(no...))
		for _, o := range look(t, c, "pod", "web-abc12-x1").Observations {
			if o.Kind == "dependency.state" && o.Payload["blocked_by"] != nil {
				return true
			}
		}
		return false
	}
	if !blames() {
		t.Error("the policy blocks the namespace, and was not found")
	}
	if blames("namespaces") {
		t.Error("the labels are unknown, and the policy was blamed")
	}
}

func TestMissingTarget(t *testing.T) {
	prod := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod"}}
	c := cluster([]runtime.Object{prod}, healthy("web"), healthy("checkout"))
	for _, tc := range []struct{ kind, name, want string }{
		{"deployment", "wbe", "deployment/wbe does not exist in namespace prod. Did you mean deployment/web?"},
		{"deployment", "payments", "deployment/payments does not exist in namespace prod"},
		{"service", "chekout", "service/chekout does not exist in namespace prod. Did you mean service/checkout?"},
		{"pod", "web", "pod/web does not exist in namespace prod. Did you mean deployment/web?"},
		{"pod", "web-abc12-x9", "pod/web-abc12-x9 does not exist in namespace prod. Did you mean pod/web-abc12-x1?"},
	} {
		res := look(t, c, tc.kind, tc.name)
		var text, md bytes.Buffer
		if err := renderText(&text, res, nil); err != nil {
			t.Fatal(err)
		}
		if first, _, _ := strings.Cut(text.String(), "\n"); first != tc.want || res.Incident.Status != model.StatusNoData {
			t.Errorf("%s/%s: %s, first line %q, want %q", tc.kind, tc.name, res.Incident.Status, first, tc.want)
		}
		if err := report.Markdown(&md, res); err != nil || !strings.Contains(md.String(), "does not exist") {
			t.Errorf("markdown = %s, %v", &md, err)
		}
	}
	gone := look(t, cluster(nil), "deployment", "web")
	if want := "deployment/web does not exist in namespace prod. That namespace does not exist either"; report.NotFound(gone) != want {
		t.Errorf("got %q", report.NotFound(gone))
	}
	if gone = look(t, cluster(nil), "namespace", "prod"); report.NotFound(gone) != "namespace/prod does not exist" {
		t.Errorf("got %q", report.NotFound(gone))
	}
	if empty := look(t, cluster([]runtime.Object{prod}), "namespace", "prod"); report.NotFound(empty) != "" || empty.Incident.Status == model.StatusNoData {
		t.Errorf("an empty namespace is there: %+v", empty.EvidenceGaps)
	}
	// No right to list means no suggestion, and still a clear answer.
	refuse(c, func(verb, _, _ string) bool { return verb == "list" })
	if got := report.NotFound(look(t, c, "deployment", "wbe")); got != "deployment/wbe does not exist in namespace prod" {
		t.Errorf("got %q", got)
	}
	gate := exitGate{threshold: "high"}
	if err := gate.finish(nil, gone); err == nil || err.Error() != "namespace/prod does not exist" {
		t.Errorf("exit gate = %v", err)
	}
}

// The list of reads that doctor checks must cover what the collectors really do.
func TestEveryReadIsOnTheList(t *testing.T) {
	bad := brokenImage("web")
	bad.spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}}}
	bad.spec.Volumes = []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}}
	zero := int32(0)
	c := cluster([]runtime.Object{pendingPod(func(*corev1.Pod) {}), suspendedJob(nil),
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "zero", Namespace: "prod"}, Spec: appsv1.DeploymentSpec{Replicas: &zero}}}, bad, healthy("db"))
	c.Resources = append(c.Resources, &metav1.APIResourceList{GroupVersion: "keda.sh/v1alpha1"})
	// The Flux labels make it read one object by name.
	labelled := customObj("apps/v1", "Deployment", "prod", "web", nil)
	labelled.SetLabels(map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system", "helm.toolkit.fluxcd.io/name": "web", "helm.toolkit.fluxcd.io/namespace": "flux-system"})
	ext := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:             "GatewayList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}:           "HTTPRouteList",
		{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}:                   "CertificateList",
		{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}: "CustomResourceDefinitionList",
		{Group: "kueue.x-k8s.io", Version: "v1beta2", Resource: "workloads"}:                  "WorkloadList",
		{Group: "keda.sh", Version: "v1alpha1", Resource: "scaledobjects"}:                    "ScaledObjectList",
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}:                 "ApplicationList",
		{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}:     "KustomizationList",
		{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}:            "HelmReleaseList",
	}, labelled)
	eng := newEngine(k8scollect.New(c).WithDynamic(ext), gitopscollect.New(ext))
	for _, kind := range []string{"pod", "deployment", "statefulset", "daemonset", "service", "job", "cronjob", "ingress", "httproute", "gateway", "namespace", "kustomization", "helmrelease", "application"} {
		for _, name := range []string{"web", "prod", "train-1", "train", "zero"} {
			if _, err := eng.Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: kind, Namespace: "prod", Name: name}, Window: api.Since(time.Hour), Scope: api.ScopeOptions{Logs: true}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := scan.Run(context.Background(), c, eng, scan.Options{Dynamic: ext}); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range append(c.Actions(), ext.Actions()...) {
		r := a.GetResource().Resource
		if a.GetSubresource() != "" {
			r += "/" + a.GetSubresource()
		}
		seen[r], seen[a.GetVerb()+" "+r] = true, true
		// Discovery, and the question what this account may do, are open to everybody.
		open := r == "resource" || r == "group" || r == "selfsubjectrulesreviews"
		if !open && !slices.ContainsFunc(k8scollect.Reads, func(x k8scollect.Read) bool {
			return x.Resource == r && x.Group == a.GetResource().Group && slices.Contains(x.Verbs, a.GetVerb())
		}) {
			t.Errorf("%s %s is read and not on the list", a.GetVerb(), r)
		}
	}
	for _, r := range []string{"list workloads", "list scaledobjects", "list applications", "list kustomizations", "get kustomizations", "list helmreleases", "get helmreleases", "get applications"} {
		if !seen[r] {
			t.Errorf("nothing did %s, so this test does not cover it", r)
		}
	}
	if len(seen) < 40 {
		t.Errorf("only %d kinds were read, so this test shows little", len(seen))
	}
}

// The new facts hold names, so a shared report must replace them.
func TestSanitizeMissingTarget(t *testing.T) {
	c := cluster(nil, healthy("webshop"))
	refuse(c, kinds("nodes", "events"))
	res := look(t, c, "deployment", "webshopp")
	res.Observations = append(res.Observations, look(t, c, "deployment", "webshop").Observations...)
	inc := record.BuildIncident(engine.Version, &api.InvestigationRequest{Target: res.Incident.Target}, res, "c")
	b, err := json.Marshal(inc)
	if err != nil {
		t.Fatal(err)
	}
	var read model.Incident
	if err := json.Unmarshal(b, &read); err != nil {
		t.Fatal(err)
	}
	clean, _ := redact.New(redact.Options{}).Incident(&read)
	b, _ = json.Marshal(clean.Observations)
	if s := string(b); strings.Contains(s, "webshop") || strings.Contains(s, `"prod"`) || !strings.Contains(s, `"lost":"node causes"`) {
		t.Errorf("sanitized = %s", s)
	}
}

func TestDoctorSaysWhatIsLimited(t *testing.T) {
	show := func(level diag.Level) string {
		f, err := os.CreateTemp(t.TempDir(), "")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := renderDoctorReport(f, &diag.Report{Checks: []diag.Check{{Name: "access", Level: level, Detail: "a\nb"}}}); err != nil {
			t.Fatal(err)
		}
		_, _ = f.Seek(0, io.SeekStart)
		b, _ := io.ReadAll(f)
		return string(b)
	}
	if s := show(diag.WARN); strings.Contains(s, "all checks passed") || !strings.Contains(s, "       a\n       b\n") {
		t.Errorf("limited access: %s", s)
	}
	if s := show(diag.OK); !strings.Contains(s, "all checks passed") {
		t.Errorf("full access: %s", s)
	}
}

// A timeout hides as much as a refusal does.
func TestScanNamesAFailedRead(t *testing.T) {
	c := up(t, brokenImage("web"))
	c.PrependReactor("list", "events", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewTimeoutError("etcd", 1)
	})
	res, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Since: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	res.Text(&b)
	if !strings.Contains(b.String(), "not checked, because they could not be read: events") {
		t.Errorf("text %s", &b)
	}
}

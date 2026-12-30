package cli

import (
	"bytes"
	"context"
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

	"github.com/GlediLami/kubetective/internal/action"
	gitopscollect "github.com/GlediLami/kubetective/internal/collect/gitops"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/recommend"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

func crashing(name string) workload {
	w := healthy(name)
	w.age = 10 * time.Minute
	w.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", RestartCount: 4, State: waiting("CrashLoopBackOff", ""),
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(time.Minute)}}}
	return w
}

func stamp(d time.Duration) string { return ago(d).UTC().Format(time.RFC3339) }

// argoApp was synced 12 minutes ago, 2 minutes before the pods of crashing().
func argoApp(name, health, ns, workload string) *unstructured.Unstructured {
	return customObj("argoproj.io/v1alpha1", "Application", "argocd", name, map[string]any{
		"spec": map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": ns}},
		"status": map[string]any{"health": map[string]any{"status": health}, "sync": map[string]any{"status": "Synced"},
			"history":   []any{map[string]any{"revision": "9f2c1a7d", "deployStartedAt": stamp(12 * time.Minute), "deployedAt": stamp(10 * time.Minute)}},
			"resources": []any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": ns, "name": workload, "status": "Synced"}}}})
}

func gitopsDiagnose(t *testing.T, refused bool, kind, name string, objs ...runtime.Object) *api.InvestigationResult {
	t.Helper()
	return gitopsDiagnoseWorkload(t, crashing("a"), refused, kind, name, objs...)
}

func gitopsDiagnoseWorkload(t *testing.T, w workload, refused bool, kind, name string, objs ...runtime.Object) *api.InvestigationResult {
	t.Helper()
	return gitopsDiagnoseIn(t, cluster(nil, w), refused, kind, name, objs...)
}

func gitopsDiagnoseIn(t *testing.T, c *fake.Clientset, refused bool, kind, name string, objs ...runtime.Object) *api.InvestigationResult {
	t.Helper()
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}:             "ApplicationList",
		{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}: "KustomizationList",
		{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}:        "HelmReleaseList",
	}, objs...)
	if refused {
		dyn.PrependReactor("list", "applications", func(a k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", nil)
		})
	}
	res, err := newEngine(k8scollect.New(c), gitopscollect.New(dyn)).Investigate(context.Background(), &api.InvestigationRequest{
		Target: model.ResourceRef{Kind: kind, Namespace: "prod", Name: name}, Window: api.Since(30 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func blamedGitOps(res *api.InvestigationResult) (names []string) {
	for _, h := range res.Hypotheses {
		if h.Category == model.CatConfig {
			names = append(names, strings.TrimPrefix(h.ID, "configregression."))
		}
	}
	return names
}

func TestAppOfAnotherTeamIsNotBlamed(t *testing.T) {
	res := gitopsDiagnose(t, false, "deployment", "a",
		argoApp("payments", "Degraded", "payments", "payments"), argoApp("alpha", "Degraded", "prod", "alpha"), argoApp("a", "Degraded", "dev", "a"))
	if got := blamedGitOps(res); len(got) != 0 {
		t.Errorf("blamed %v", got)
	}
	for _, o := range res.Observations {
		if strings.HasPrefix(o.Kind, "gitops.") {
			t.Errorf("collected %+v", o)
		}
	}
	wantTop(t, res, model.CatCrashLoop, "")
}

func TestAppThatManagesTheWorkloadIsBlamed(t *testing.T) {
	kustomization := customObj("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", map[string]any{"status": map[string]any{
		"conditions": []any{map[string]any{"type": "Ready", "status": "False", "reason": "HealthCheckFailed", "message": "health check failed"}},
		"history":    []any{map[string]any{"digest": "sha256:1", "firstReconciled": stamp(7 * time.Minute), "lastReconciledDuration": "5m0s", "metadata": map[string]any{"revision": "main@sha1:9f2c1a7d"}}}}})
	labelled := customObj("apps/v1", "Deployment", "prod", "a", nil)
	labelled.SetLabels(map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"})
	for name, c := range map[string]struct {
		objs []runtime.Object
		want string
	}{
		"argo cd":             {[]runtime.Object{argoApp("team-shop", "Degraded", "prod", "a"), argoApp("payments", "Degraded", "payments", "payments")}, "team-shop"},
		"flux in flux-system": {[]runtime.Object{labelled, kustomization}, "apps"},
	} {
		for _, target := range [][2]string{{"deployment", "a"}, {"pod", "a-abc12-x1"}, {"namespace", "prod"}} {
			t.Run(name+"/"+target[0], func(t *testing.T) {
				res := gitopsDiagnose(t, false, target[0], target[1], c.objs...)
				if got := blamedGitOps(res); len(got) != 1 || got[0] != c.want {
					t.Fatalf("blamed %v, want %s", got, c.want)
				}
				wantTop(t, res, model.CatConfig, "a change preceded the incident")
				traced := false
				for _, e := range res.Evidence {
					traced = traced || e.ID == "configregression."+c.want+".change" && len(e.Facts) > 0
				}
				if !traced {
					t.Error("the change on the workload is not linked to the app")
				}
			})
		}
	}
}

// A workload that crashes makes its own app Degraded. Only a change of the
// workload shortly before the failure makes the app a cause.
func TestTroubleOfAnAppIsNoChange(t *testing.T) {
	const day = 24 * time.Hour
	set := func(v any, path ...string) func(*unstructured.Unstructured) {
		return func(u *unstructured.Unstructured) { _ = unstructured.SetNestedField(u.Object, v, path...) }
	}
	synced := func(started, finished time.Duration) func(*unstructured.Unstructured) {
		return set([]any{map[string]any{"revision": "9f2c1a7d", "deployStartedAt": stamp(started), "deployedAt": stamp(finished)}}, "status", "history")
	}
	resource := func(sync, health string) func(*unstructured.Unstructured) {
		return set([]any{map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "a", "status": sync, "health": map[string]any{"status": health}},
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "b", "status": "OutOfSync", "health": map[string]any{"status": "Degraded"}}}, "status", "resources")
	}
	operation := func(status, message string) func(*unstructured.Unstructured) {
		return set(map[string]any{"startedAt": stamp(12 * time.Minute), "finishedAt": stamp(10 * time.Minute), "syncResult": map[string]any{"revision": "9f2c1a7d", "resources": []any{
			map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "a", "status": status, "message": message}}}}, "status", "operationState")
	}
	oos := set("OutOfSync", "status", "sync", "status")
	old := crashing("a")
	old.age = 3 * day
	old.status.ContainerStatuses[0].State = running(false, time.Minute)
	old.status.ContainerStatuses[0].LastTerminationState.Terminated.FinishedAt = ago(2 * time.Minute)
	type change = func(*unstructured.Unstructured)
	for name, c := range map[string]struct {
		w       workload
		changes []change
		claim   string // of the regression, or nothing
		top     bool
	}{
		"its own crash":             {crashing("a"), []change{synced(3*day, 3*day), resource("Synced", "Degraded")}, "", false},
		"another resource":          {crashing("a"), []change{synced(3*day, 3*day), oos, resource("Synced", "Healthy")}, "", false},
		"no state per resource":     {crashing("a"), []change{synced(3*day, 3*day), oos}, "", false},
		"synced after the failure":  {crashing("a"), []change{synced(5*time.Minute, 4*time.Minute)}, "", false},
		"synced long before":        {crashing("a"), []change{synced(2*time.Hour, 2*time.Hour)}, "", false},
		"pod older than the sync":   {old, []change{synced(12*time.Minute, 10*time.Minute)}, "", false},
		"sync changed other things": {crashing("a"), []change{operation("Synced", "deployment.apps/a unchanged")}, "", false},
		"synced shortly before":     {crashing("a"), []change{operation("Synced", "deployment.apps/a configured")}, "a change preceded the incident. Argo CD application shop deployed revision 9f2c1a7d 2 minutes before the failure", true},
		// The cause is not known then. It is a hint below the crash loop.
		"differs from git": {crashing("a"), []change{synced(3*day, 3*day), oos, resource("OutOfSync", "Degraded")}, "a differs from Git, says Argo CD application shop", false},
		"not applied":      {crashing("a"), []change{operation("SyncFailed", "admission webhook denied the request")}, "Argo CD application shop could not apply a", false},
	} {
		t.Run(name, func(t *testing.T) {
			app := argoApp("shop", "Degraded", "prod", "a")
			for _, change := range c.changes {
				change(app)
			}
			res := gitopsDiagnoseWorkload(t, c.w, false, "deployment", "a", app)
			claim := ""
			for _, h := range res.Hypotheses {
				if h.Category == model.CatConfig {
					claim = h.Claim
				}
			}
			if (claim == "") != (c.claim == "") || !strings.Contains(claim, c.claim) {
				t.Errorf("claim %q, want %q", claim, c.claim)
			}
			if top := topHypothesis(res); top == nil || (top.Category == model.CatConfig) != c.top {
				t.Errorf("top = %+v", top)
			}
		})
	}
}

// Its app is in trouble because of something else: a Service has no pods.
func TestAppOfAServiceIsNotBlamed(t *testing.T) {
	app := argoApp("network", "Degraded", "prod", "x")
	list, _, _ := unstructured.NestedSlice(app.Object, "status", "resources")
	_ = unstructured.SetNestedSlice(app.Object, append(list, map[string]any{"group": "", "kind": "Service", "namespace": "prod", "name": "a"}), "status", "resources")
	if got := blamedGitOps(gitopsDiagnose(t, false, "deployment", "a", app)); len(got) != 0 {
		t.Errorf("blamed %v", got)
	}
}

func TestRefusedGitOpsIsAGap(t *testing.T) {
	res := gitopsDiagnose(t, true, "deployment", "a")
	var out bytes.Buffer
	if err := renderText(&out, res, nil); err != nil {
		t.Fatal(err)
	}
	const want = "no permission to read applications.argoproj.io. Not checked: changes by Argo CD"
	if n := strings.Count(out.String(), want); n != 1 || strings.Contains(out.String(), "collector gitops failed") {
		t.Errorf("gap shown %d times:\n%s", n, out.String())
	}
}

// syncedNow is a sync that ended 10 minutes ago, with one message for a.
func syncedNow(app *unstructured.Unstructured, message string) *unstructured.Unstructured {
	_ = unstructured.SetNestedField(app.Object, map[string]any{"startedAt": stamp(12 * time.Minute), "finishedAt": stamp(10 * time.Minute), "syncResult": map[string]any{"revision": "9f2c1a7d", "resources": []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "a", "status": "Synced", "message": message}}}}, "status", "operationState")
	return app
}

// onlyHinted wants the deploy named, and neither blamed nor rolled back.
func onlyHinted(t *testing.T, res *api.InvestigationResult, hint string) {
	t.Helper()
	if got := blamedGitOps(res); len(got) != 0 {
		t.Errorf("blamed %v", got)
	}
	for _, r := range res.Recommendations {
		if strings.HasPrefix(r.Action, "roll back") {
			t.Errorf("advice: %s", r.Action)
		}
	}
	got := ""
	for _, g := range res.EvidenceGaps {
		if g.Category == "unverified-deploy" {
			got += g.Description
		}
	}
	if (got == "") != (hint == "") || !strings.Contains(got, hint) {
		t.Errorf("hint %q, want %q", got, hint)
	}
}

// The pod is new, as after a drain, an eviction or a scale-up. Only a ReplicaSet
// that was made during the sync shows that the sync changed the Deployment.
func TestNewPodIsNoProofOfAChange(t *testing.T) {
	const old = 400 * time.Hour
	const hint = "Argo CD application shop deployed revision 9f2c1a7d 2 minutes before the failure. Nothing shows that it changed a"
	sets := func(change func(rs *appsv1.ReplicaSet, c *fake.Clientset)) *fake.Clientset {
		c, ctx := cluster(nil, crashing("a")), context.Background()
		rs, err := c.AppsV1().ReplicaSets("prod").Get(ctx, "a-abc12", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		change(rs, c)
		if _, err := c.AppsV1().ReplicaSets("prod").Update(ctx, rs, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	aged := func() *fake.Clientset {
		return sets(func(rs *appsv1.ReplicaSet, _ *fake.Clientset) { rs.CreationTimestamp = ago(old) })
	}
	shop := func() *unstructured.Unstructured { return argoApp("shop", "Degraded", "prod", "a") }

	t.Run("server-side apply", func(t *testing.T) {
		onlyHinted(t, gitopsDiagnoseIn(t, aged(), false, "deployment", "a", syncedNow(shop(), "deployment.apps/a serverside-applied")), hint)
	})
	t.Run("server-side apply with a new ReplicaSet", func(t *testing.T) {
		res := gitopsDiagnose(t, false, "deployment", "a", syncedNow(shop(), "deployment.apps/a serverside-applied"))
		wantTop(t, res, model.CatConfig, "Argo CD application shop deployed revision 9f2c1a7d")
		if !strings.HasPrefix(res.Recommendations[0].Action, "revert revision 9f2c1a7d in Git, from where Argo CD application shop applies it") {
			t.Errorf("advice %q", res.Recommendations[0].Action)
		}
	})
	t.Run("the sync before the last one", func(t *testing.T) {
		app := syncedNow(shop(), "deployment.apps/a unchanged")
		_ = unstructured.SetNestedSlice(app.Object, []any{
			map[string]any{"revision": "1111111", "deployStartedAt": stamp(14 * time.Minute), "deployedAt": stamp(13 * time.Minute)},
			map[string]any{"revision": "9f2c1a7d", "deployStartedAt": stamp(12 * time.Minute), "deployedAt": stamp(11 * time.Minute)}}, "status", "history")
		onlyHinted(t, gitopsDiagnoseIn(t, aged(), false, "deployment", "a", app), "deployed revision 1111111 4 minutes before the failure")
	})
	// The old ReplicaSet gets the highest revision, and keeps its age.
	t.Run("rollback", func(t *testing.T) {
		c := sets(func(rs *appsv1.ReplicaSet, c *fake.Clientset) {
			bad := rs.DeepCopy()
			bad.Name, bad.UID, bad.CreationTimestamp = "a-bad99", "r-bad", ago(3*time.Hour)
			bad.Annotations = map[string]string{"deployment.kubernetes.io/revision": "2"}
			if _, err := c.AppsV1().ReplicaSets("prod").Create(context.Background(), bad, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			rs.CreationTimestamp, rs.Annotations = ago(old), map[string]string{"deployment.kubernetes.io/revision": "3"}
		})
		onlyHinted(t, gitopsDiagnoseIn(t, c, false, "deployment", "a", syncedNow(shop(), "deployment.apps/a configured")), hint)
	})
	t.Run("the broken pod runs the old version", func(t *testing.T) {
		c := sets(func(rs *appsv1.ReplicaSet, c *fake.Clientset) {
			next := rs.DeepCopy()
			next.Name, next.UID, next.CreationTimestamp = "a-new77", "r-new", ago(11*time.Minute)
			next.Annotations = map[string]string{"deployment.kubernetes.io/revision": "2"}
			if _, err := c.AppsV1().ReplicaSets("prod").Create(context.Background(), next, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			rs.CreationTimestamp, rs.Annotations = ago(old), map[string]string{"deployment.kubernetes.io/revision": "1"}
		})
		onlyHinted(t, gitopsDiagnoseIn(t, c, false, "deployment", "a", syncedNow(shop(), "deployment.apps/a configured")), hint)
	})
	t.Run("ReplicaSets may not be read", func(t *testing.T) {
		c := cluster(nil, crashing("a"))
		c.PrependReactor("list", "replicasets", func(a k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", nil)
		})
		onlyHinted(t, gitopsDiagnoseIn(t, c, false, "pod", "a-abc12-x1", syncedNow(shop(), "deployment.apps/a configured")), hint)
	})
}

func fluxRevision() (k *unstructured.Unstructured, labelled func(apiVersion, kind, name string) *unstructured.Unstructured) {
	k = customObj("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", map[string]any{"status": map[string]any{"history": []any{
		map[string]any{"digest": "sha256:2", "firstReconciled": stamp(12 * time.Minute), "lastReconciled": stamp(12 * time.Minute), "lastReconciledDuration": "5s", "metadata": map[string]any{"revision": "main@sha1:9f2c1a7d"}}}}})
	return k, func(apiVersion, kind, name string) *unstructured.Unstructured {
		u := customObj(apiVersion, kind, "prod", name, nil)
		u.SetLabels(map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"})
		return u
	}
}

func TestStatefulSetChangedByFlux(t *testing.T) {
	k, labelled := fluxRevision()
	own := []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", UID: "s"}}
	run := func(created time.Duration) *api.InvestigationResult {
		w := crashing("db")
		at, one := ago(10*time.Minute), int32(1)
		w.status.StartTime = &at
		return gitopsDiagnoseIn(t, answerLogs(fake.NewSimpleClientset(
			&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", UID: "s", CreationTimestamp: ago(400 * time.Hour)}, Spec: appsv1.StatefulSetSpec{Replicas: &one}},
			&appsv1.ControllerRevision{ObjectMeta: metav1.ObjectMeta{Name: "db-7c9", Namespace: "prod", CreationTimestamp: ago(created), OwnerReferences: own}, Revision: 2},
			&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "prod", CreationTimestamp: at, OwnerReferences: own, Labels: map[string]string{"controller-revision-hash": "db-7c9"}}, Spec: w.spec, Status: w.status})),
			false, "statefulset", "db", k, labelled("apps/v1", "StatefulSet", "db"))
	}
	wantTop(t, run(12*time.Minute), model.CatConfig, "Flux Kustomization apps deployed revision main@sha1:9f2c1a7d 2 minutes before the failure")
	onlyHinted(t, run(400*time.Hour), "Flux Kustomization apps deployed revision main@sha1:9f2c1a7d")
}

// Every run of a CronJob makes a new pod. Runs that differ show a change.
func TestCronJobRunAfterAFluxRevision(t *testing.T) {
	k, labelled := fluxRevision()
	yes := true
	job := func(n, image string, age time.Duration) *batchv1.Job {
		return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "nightly-" + n, Namespace: "prod", UID: types.UID("j" + n), CreationTimestamp: ago(age), OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly", UID: "c1", Controller: &yes}}},
			Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image}}}}}}
	}
	run := func(jobs ...runtime.Object) *api.InvestigationResult {
		at := ago(10 * time.Minute)
		c := fake.NewSimpleClientset(append(jobs,
			&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "prod", UID: "c1", CreationTimestamp: ago(1000 * time.Hour)}, Spec: batchv1.CronJobSpec{Schedule: "*/10 * * * *"}},
			&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "nightly-2-x", Namespace: "prod", CreationTimestamp: at, OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: "nightly-2", UID: "j2", Controller: &yes}}},
				Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "x"}}},
				Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(9 * time.Minute)}}}}}})...)
		return gitopsDiagnoseIn(t, answerLogs(c), false, "cronjob", "nightly", k, labelled("batch/v1", "CronJob", "nightly"))
	}
	onlyHinted(t, run(job("2", "x:1", 10*time.Minute)), "Nothing shows that it changed nightly")
	onlyHinted(t, run(job("1", "x:1", 20*time.Minute), job("2", "x:1", 10*time.Minute)), "Nothing shows that it changed nightly")
	if got := blamedGitOps(run(job("1", "x:1", 20*time.Minute), job("2", "x:2", 10*time.Minute))); len(got) != 1 {
		t.Errorf("the image changed between the runs, blamed %v", got)
	}
}

func TestApplicationOfTheSameName(t *testing.T) {
	d := customObj("apps/v1", "Deployment", "prod", "a", nil)
	d.SetAnnotations(map[string]string{"argocd.argoproj.io/tracking-id": "a:apps/Deployment:prod/a"})
	idle := func(app *unstructured.Unstructured) *unstructured.Unstructured {
		_ = unstructured.SetNestedSlice(app.Object, []any{map[string]any{"revision": "good", "deployStartedAt": stamp(100 * time.Hour), "deployedAt": stamp(100 * time.Hour)}}, "status", "history")
		return app
	}
	theirs := argoApp("a", "Degraded", "prod", "a")
	theirs.SetNamespace("team-b")
	remote := theirs.DeepCopy()
	_ = unstructured.SetNestedField(remote.Object, "https://remote.example:6443", "spec", "destination", "server")
	onlyHinted(t, gitopsDiagnose(t, false, "deployment", "a", d, idle(argoApp("a", "Healthy", "prod", "a")), remote), "")

	// Without a mark both manage it. The one that changed it counts, in any order.
	theirs.SetNamespace("aaa")
	wantTop(t, gitopsDiagnose(t, false, "deployment", "a", idle(argoApp("a", "Healthy", "prod", "a")), theirs), model.CatConfig, "Argo CD application aaa/a deployed")
	theirs.SetNamespace("zzz")
	wantTop(t, gitopsDiagnose(t, false, "deployment", "a", idle(argoApp("a", "Healthy", "prod", "a")), theirs), model.CatConfig, "Argo CD application zzz/a deployed")
}

// The workload differs from Git and nothing says since when.
func TestNoRollbackWithoutAChange(t *testing.T) {
	h := &model.Hypothesis{Category: model.CatConfig, Score: &model.ScoreBreakdown{}, Evidence: []string{"configregression.shop.hint"}}
	if got := recommend.ForTop(h, model.ResourceRef{Kind: "deployment", Name: "a"}); len(got) != 1 || strings.Contains(got[0].Action, "roll back") {
		t.Errorf("advice %+v", got)
	}
}

const gitHash = "5cdf5240a400fac07b15062daa9ed1ea17f6cfc2"

// A scan looks at one pod, and an investigation at the whole workload.
func TestScanAgreesWithInvestigate(t *testing.T) {
	app := argoApp("shop", "Degraded", "prod", "a")
	_ = unstructured.SetNestedSlice(app.Object, []any{map[string]any{"revision": gitHash, "deployStartedAt": stamp(12 * time.Minute), "deployedAt": stamp(10 * time.Minute)}}, "status", "history")
	dyn := func() *dynfake.FakeDynamicClient {
		return dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}:             "ApplicationList",
			{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"}: "KustomizationList",
			{Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases"}:        "HelmReleaseList"}, app)
	}
	c := cluster(nil, crashing("a"))
	eng := newEngine(k8scollect.New(c), gitopscollect.New(dyn()))
	res, err := eng.Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "a"}, Window: api.Since(30 * time.Minute), Scope: api.ScopeOptions{Logs: true}})
	if err != nil {
		t.Fatal(err)
	}
	run := func(noLogs bool) scan.Item {
		out, err := scan.Run(context.Background(), c, eng, scan.Options{Namespace: "prod", NoLogs: noLogs})
		if err != nil || len(out.Items) != 1 {
			t.Fatalf("%+v %v", out, err)
		}
		return out.Items[0]
	}
	if top := topHypothesis(res); run(false).Cause != top.Claim || run(false).Confidence != top.Score.Score {
		t.Errorf("scan says %q, investigate %q", run(false).Cause, top.Claim)
	}
	if got := run(true).Cause; !strings.Contains(got, "deployed revision 5cdf5240 2 minutes") {
		t.Errorf("without the log: %q", got)
	}
}

// Whatever the cause is, a rollback in the cluster does not last under GitOps.
func TestAdviceForAManagedWorkload(t *testing.T) {
	oom := crashing("a")
	oom.status.ContainerStatuses[0].LastTerminationState.Terminated.Reason = "OOMKilled"
	image := crashing("a")
	image.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", State: waiting("ImagePullBackOff", "not found")}
	for name, w := range map[string]workload{"crash": crashing("a"), "memory": oom, "image": image} {
		for _, target := range [][2]string{{"deployment", "a"}, {"pod", "a-abc12-x1"}, {"namespace", "prod"}} {
			app := argoApp("shop", "Degraded", "prod", "a")
			_ = unstructured.SetNestedSlice(app.Object, []any{map[string]any{"revision": gitHash, "deployStartedAt": stamp(90 * time.Hour), "deployedAt": stamp(90 * time.Hour)}}, "status", "history")
			res := gitopsDiagnoseIn(t, withEarlier(t, w, 1), false, target[0], target[1], app)
			if len(res.Recommendations) == 0 || !strings.Contains(res.Recommendations[0].Action, "in Git") || !strings.Contains(res.Recommendations[0].Action, "Argo CD application shop") || strings.Contains(res.Recommendations[0].Action, "5cdf") {
				t.Errorf("%s of %s: %+v", name, target[0], res.Recommendations)
			}
			acts := action.Plan(res)
			if len(acts) == 0 || acts[0].Type != action.Rollback {
				t.Errorf("%s of %s: no rollback in %+v", name, target[0], acts)
			}
			for _, a := range acts {
				if want := "Argo CD application shop manages deployment/a and can undo this. Revert the change in Git instead, or pause the sync first"; a.Type == action.Rollback && a.Warning != want {
					t.Errorf("%s of %s: warning %q", name, target[0], a.Warning)
				}
			}
		}
	}
	// Without GitOps the advice stays.
	res := gitopsDiagnoseIn(t, withEarlier(t, crashing("a"), 1), false, "deployment", "a")
	if acts := action.Plan(res); strings.Contains(res.Recommendations[0].Action, "Git") || len(acts) != 1 || acts[0].Warning != "" {
		t.Errorf("%+v, %+v", res.Recommendations, acts)
	}
	// The proven change is named, also after the rollback.
	acts := action.Plan(gitopsDiagnoseIn(t, withEarlier(t, crashing("a"), 1), false, "deployment", "a", argoApp("shop", "Degraded", "prod", "a")))
	var out strings.Builder
	renderApplied(&out, acts[0], "rolled back deployment/a to revision 1")
	if !strings.Contains(out.String(), "WARNING: Argo CD application shop manages deployment/a and can undo this. Revert revision 9f2c1a7d in Git") {
		t.Errorf("after the rollback: %s", out.String())
	}
}

func TestFluxCannotApplyAndTheWorkloadIsHealthy(t *testing.T) {
	d := customObj("apps/v1", "Deployment", "prod", "a", nil)
	d.SetLabels(map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"})
	for _, c := range []struct{ status, reason, message, want string }{
		{"False", "ReconciliationFailed", `Service/prod/x dry-run failed (Invalid): Service "x" is invalid`, `the newest change of Flux Kustomization apps failed, so what runs can be older than what is in Git: The API server refuses service/prod/x of the update, because a field is not valid: Service/prod/x dry-run failed (Invalid): Service "x" is invalid`},
		{"False", "HealthCheckFailed", "health check failed after 30s: timeout waiting for: [Deployment/prod/b status: 'InProgress']", ""},
		{"True", "ReconciliationSucceeded", "Applied revision: main@sha1:" + gitHash, ""},
		{"Unknown", "Progressing", "Reconciliation in progress", ""},
	} {
		k := customObj("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", map[string]any{"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Ready", "status": c.status, "reason": c.reason, "message": c.message}}}})
		res := gitopsDiagnoseWorkload(t, healthy("a"), false, "deployment", "a", d, k)
		got := ""
		for _, g := range res.EvidenceGaps {
			if g.Category == "change-not-applied" {
				got += g.Description
			}
		}
		if got != c.want || len(res.Hypotheses) != 0 {
			t.Errorf("%s: %q, %d causes", c.reason, got, len(res.Hypotheses))
		}
	}
}

// The version before crashed too, so the rollout did not bring the failure. An
// investigation of one pod has to know that as well.
func TestCrashOfTheVersionBefore(t *testing.T) {
	yes, two := true, int32(1)
	tmpl := func(image string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image}}}}
	}
	set := func(hash, rev, image string, age time.Duration) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "a-" + hash, Namespace: "prod", UID: types.UID(hash), CreationTimestamp: ago(age), Labels: map[string]string{"pod-template-hash": hash},
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": rev},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "a", UID: "d", Controller: &yes}}}, Spec: appsv1.ReplicaSetSpec{Template: tmpl(image)}}
	}
	pod := func(hash string, age time.Duration, st corev1.ContainerStatus, conds ...corev1.PodCondition) *corev1.Pod {
		at := ago(age)
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "a-" + hash + "-x", Namespace: "prod", CreationTimestamp: at, Labels: map[string]string{"app": "a", "pod-template-hash": hash}, OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "a-" + hash, UID: types.UID(hash), Controller: &yes}}},
			Spec: tmpl("x").Spec, Status: corev1.PodStatus{Phase: corev1.PodRunning, StartTime: &at, Conditions: conds, ContainerStatuses: []corev1.ContainerStatus{st}}}
	}
	crashed := crashing("a").status.ContainerStatuses[0]
	up := corev1.ContainerStatus{Name: "app", Ready: true, State: running(true, time.Hour)}
	unready := func(since time.Duration) corev1.PodCondition {
		return corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: ago(since)}
	}
	for name, c := range map[string]struct {
		old   *corev1.Pod
		named bool
	}{
		"healthy before":              {pod("old", time.Hour, up), true},
		"gone":                        {nil, true},
		"crashed before":              {pod("old", time.Hour, crashed), false},
		"not ready before":            {pod("old", time.Hour, corev1.ContainerStatus{Name: "app", State: running(false, time.Hour)}, unready(50*time.Minute)), false},
		"not ready since the rollout": {pod("old", time.Hour, corev1.ContainerStatus{Name: "app", State: running(false, time.Hour)}, unready(5*time.Minute)), true},
	} {
		for _, target := range [][2]string{{"deployment", "a"}, {"pod", "a-new-x"}} {
			objs := []runtime.Object{set("old", "1", "a:1", time.Hour), set("new", "2", "a:2", 10*time.Minute), pod("new", 10*time.Minute, crashed),
				&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "prod", UID: "d", CreationTimestamp: ago(time.Hour)}, Spec: appsv1.DeploymentSpec{Replicas: &two, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "a"}}, Template: tmpl("a:2")}}}
			if c.old != nil {
				objs = append(objs, c.old)
			}
			res := gitopsDiagnoseIn(t, answerLogs(fake.NewSimpleClientset(objs...)), false, target[0], target[1])
			if len(res.Hypotheses) == 0 {
				t.Fatalf("%s, %s: no cause", name, target[0])
			}
			named := false
			for _, h := range res.Hypotheses {
				named = named || strings.Contains(h.Claim, "It came with the last rollout")
			}
			if named != c.named {
				t.Errorf("%s, %s: %q", name, target[0], res.Hypotheses[0].Claim)
			}
		}
	}
}

// Flux moves the revision of an entry to every later commit with the same
// manifests. Before the failure it still says "this one or an earlier one". A
// commit that came after the failure must not be named.
func TestFluxRevisionAfterAnInterval(t *testing.T) {
	run := func(seen time.Duration, made time.Duration) *api.InvestigationResult {
		k := customObj("kustomize.toolkit.fluxcd.io/v1", "Kustomization", "flux-system", "apps", map[string]any{"status": map[string]any{"history": []any{
			map[string]any{"digest": "sha256:2", "firstReconciled": stamp(25 * time.Minute), "lastReconciled": stamp(seen), "lastReconciledDuration": "5s", "metadata": map[string]any{"revision": "main@sha1:9f2c1a7d"}}}}})
		_, labelled := fluxRevision()
		c := cluster(nil, crashing("a"))
		rs, err := c.AppsV1().ReplicaSets("prod").Get(context.Background(), "a-abc12", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		rs.CreationTimestamp = ago(made)
		if _, err := c.AppsV1().ReplicaSets("prod").Update(context.Background(), rs, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		return gitopsDiagnoseIn(t, c, false, "deployment", "a", k, labelled("apps/v1", "Deployment", "a"))
	}
	const want = "Flux Kustomization apps deployed revision main@sha1:9f2c1a7d or an earlier one with the same manifests 15 minutes before the failure"
	res := run(12*time.Minute, 25*time.Minute)
	wantTop(t, res, model.CatConfig, want)
	if do := advice(t, res); strings.Contains(do, "9f2c1a7d") {
		t.Errorf("the advice names a revision that is not certain: %q", do)
	}
	wantWho(t, res.Who, model.SideUnclear, "deployed revision main@sha1:9f2c1a7d or an earlier one with the same manifests, and the broken pods")
	onlyHinted(t, run(12*time.Minute, 400*time.Hour), want)

	res = run(2*time.Minute, 25*time.Minute)
	wantTop(t, res, model.CatConfig, "Flux Kustomization apps deployed a change 15 minutes before the failure")
	if top := topHypothesis(res); strings.Contains(top.Claim, "9f2c1a7d") {
		t.Errorf("the commit came after the failure: %s", top.Claim)
	}
}

// The workload runs well, so nothing else would tell that the sync fails.
func TestFailedSyncOfAHealthyWorkload(t *testing.T) {
	run := func(state map[string]any) string {
		app := argoApp("shop", "Healthy", "prod", "a")
		_ = unstructured.SetNestedField(app.Object, "OutOfSync", "status", "sync", "status")
		_ = unstructured.SetNestedField(app.Object, state, "status", "operationState")
		res := gitopsDiagnoseWorkload(t, healthy("a"), false, "deployment", "a", app)
		if top := topHypothesis(res); top != nil {
			t.Errorf("a failed sync is no incident: %+v", top)
		}
		for _, g := range res.EvidenceGaps {
			if g.Category == "change-not-applied" {
				return g.Description
			}
		}
		return ""
	}
	state := map[string]any{"phase": "Running", "retryCount": int64(3), "startedAt": stamp(12 * time.Minute), "syncResult": map[string]any{"revision": "9f2c1a7d", "resources": []any{
		map[string]any{"group": "apps", "kind": "Deployment", "namespace": "prod", "name": "a", "status": "SyncFailed", "message": "field is immutable"}}}}
	if got := run(state); got != "the last sync of Argo CD application shop failed, so what runs can be older than what is in Git: Deployment/prod/a field is immutable" {
		t.Errorf("%q", got)
	}
	if got := run(map[string]any{"phase": "Succeeded", "startedAt": stamp(12 * time.Minute)}); got != "" {
		t.Errorf("nothing failed: %q", got)
	}
}

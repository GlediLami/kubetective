package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// installed are the kinds of the test cluster: group/version, plural, kind.
var installed = [][3]string{
	{"kustomize.toolkit.fluxcd.io/v1", "kustomizations", "Kustomization"},
	{"helm.toolkit.fluxcd.io/v2", "helmreleases", "HelmRelease"},
	{"source.toolkit.fluxcd.io/v1", "gitrepositories", "GitRepository"},
	{"argoproj.io/v1alpha1", "applications", "Application"},
	{"external-secrets.io/v1", "externalsecrets", "ExternalSecret"},
	{"postgresql.cnpg.io/v1", "clusters", "Cluster"},
	{"kafka.strimzi.io/v1beta2", "kafkas", "Kafka"},
	{"core.strimzi.io/v1beta2", "strimzipodsets", "StrimziPodSet"},
	{"monitoring.coreos.com/v1", "prometheuses", "Prometheus"},
	{"serving.knative.dev/v1", "services", "Service"},
	{"serving.knative.dev/v1", "revisions", "Revision"},
	{"cert-manager.io/v1", "certificates", "Certificate"},
	{"cert-manager.io/v1", "issuers", "Issuer"},
	{"resources.gardener.cloud/v1alpha1", "managedresources", "ManagedResource"},
	{"s3.aws.upbound.io/v1beta1", "buckets", "Bucket"},
	{"tekton.dev/v1", "pipelineruns", "PipelineRun"},
}

var routeLists = map[schema.GroupVersionResource]string{
	{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:   "GatewayList",
	{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}: "HTTPRouteList",
	{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}:         "CertificateList",
}

// world is a cluster with those kinds. Every object with more than one line is
// YAML, as the controller writes it.
type world struct {
	client *fake.Clientset
	dyn    *dynfake.FakeDynamicClient
}

func newWorld(t *testing.T, typed []runtime.Object, custom ...string) world {
	t.Helper()
	w := world{client: fake.NewClientset(typed...)}
	lists := maps.Clone(routeLists) // asked for without discovery
	groups := map[string]*metav1.APIResourceList{}
	for _, k := range installed {
		gv, _ := schema.ParseGroupVersion(k[0])
		lists[gv.WithResource(k[1])] = k[2] + "List"
		if groups[k[0]] == nil {
			groups[k[0]] = &metav1.APIResourceList{GroupVersion: k[0]}
			w.client.Resources = append(w.client.Resources, groups[k[0]])
		}
		groups[k[0]].APIResources = append(groups[k[0]].APIResources,
			metav1.APIResource{Name: k[1], Kind: k[2], Namespaced: true, Verbs: []string{"get", "list"}},
			metav1.APIResource{Name: k[1] + "/status", Kind: k[2], Namespaced: true, Verbs: []string{"get"}})
	}
	var objs []runtime.Object
	for _, text := range custom {
		u := &unstructured.Unstructured{}
		if err := yaml.Unmarshal([]byte(text), &u.Object); err != nil {
			t.Fatalf("%v in\n%s", err, text)
		}
		objs = append(objs, u)
	}
	w.dyn = dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objs...)
	return w
}

func (w world) scan(t *testing.T, inv api.Investigator, opt Options) *Result {
	t.Helper()
	opt.Now, opt.Since, opt.Dynamic = now, 30*time.Minute, w.dyn
	res, err := Run(context.Background(), w.client, inv, opt)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// lines is one line for each item: the target, what it holds back, and what
// fails because of it.
func lines(r *Result) string {
	var out []string
	for _, it := range r.Items {
		s := it.Target.String()
		if it.Objects != nil {
			s = fmt.Sprintf("%d %s %s", it.Objects.Count, it.Objects.Kind, it.Objects.Reason)
		}
		for _, a := range it.Affects {
			s += " <" + a
		}
		for _, a := range it.AlsoFailing {
			s += " +" + a
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

func textOf(r *Result) string {
	var b bytes.Buffer
	r.Text(&b)
	return b.String()
}

func kustomization(name, reason, message string) string {
	return fmt.Sprintf(`
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: %s, namespace: flux-system, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {interval: 10m, sourceRef: {kind: GitRepository, name: flux-system}}
status:
  lastAppliedRevision: main@sha1:aaa
  inventory: {entries: [{id: prod_%s_apps_Deployment, v: v1}]}
  conditions: [{type: Ready, status: "False", reason: %s, message: %q, lastTransitionTime: "2026-09-28T09:00:00Z"}]
`, name, name, reason, message)
}

func application(name, health string) string {
	return fmt.Sprintf(`
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: %s, namespace: argocd, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {destination: {server: "https://kubernetes.default.svc", namespace: prod}}
status:
  health: {status: %s}
  sync: {status: Synced, revision: aaa}
  resources: [{group: apps, kind: Deployment, namespace: prod, name: %s, status: Synced}]
`, name, health, name)
}

func TestFailedUpdatesNextToBrokenWorkloads(t *testing.T) {
	broken := []runtime.Object{pod("api-1", of("api"), crashing)}
	healthMsg := "health check failed after 5m0s: timeout waiting for: [Deployment/prod/api status: 'InProgress']"
	for name, c := range map[string]struct {
		typed  []runtime.Object
		custom []string
		want   string
	}{
		"nothing": {nil, nil, ""},
		"the old pods still run": {[]runtime.Object{pod("api-1", of("api"))}, []string{kustomization("api", "BuildFailed", "kustomize build failed: x")},
			"kustomization/flux-system/api"},
		"the workload explains the update": {broken, []string{kustomization("api", "HealthCheckFailed", healthMsg)},
			"deployment/prod/api +kustomization/flux-system/api"},
		"a health check of something else": {broken, []string{kustomization("api", "HealthCheckFailed", strings.ReplaceAll(healthMsg, "api", "web"))},
			"deployment/prod/api; kustomization/flux-system/api"},
		// The manifests are wrong whether or not the old pods crash.
		"a build error is not the fault of the workload": {broken, []string{kustomization("api", "BuildFailed", "kustomize build failed: x")},
			"deployment/prod/api; kustomization/flux-system/api"},
		"a degraded app belongs to its workload": {broken, []string{application("api", "Degraded")}, "deployment/prod/api +application/argocd/api"},
		"a degraded app of another workload":     {broken, []string{application("web", "Degraded")}, "deployment/prod/api"},
		"a healthy app":                          {broken, []string{application("api", "Healthy")}, "deployment/prod/api"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := lines(newWorld(t, c.typed, c.custom...).scan(t, &verdicts{}, Options{})); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestUpdateThatFailedToBringWhatThePodWaitsFor(t *testing.T) {
	refused := "ConfigMap/prod/api-config dry-run failed (Forbidden): configmaps \"api-config\" is forbidden: User \"system:serviceaccount:prod:x\" cannot patch resource"
	v := &verdicts{byPod: map[string]*api.InvestigationResult{
		"api-1": verdict(model.SevHigh, 0.9, model.CatMissingConfig, `Missing ConfigMap "api-config": the container cannot start`),
		"web-1": verdict(model.SevHigh, 0.9, model.CatMissingConfig, `Missing ConfigMap "web-config": the container cannot start`),
	}}
	res := newWorld(t, []runtime.Object{pod("api-1", of("api"), crashing), pod("web-1", of("web"), crashing)},
		kustomization("api", "ReconciliationFailed", refused)).scan(t, v, Options{})
	if got := lines(res); got != "kustomization/flux-system/api <deployment/prod/api; deployment/prod/web" {
		t.Errorf("got %s", got)
	}
}

// The workloads are one group, and the update that should bring the object stands behind it.
func TestGroupBehindAFailedUpdate(t *testing.T) {
	refused := "ConfigMap/prod/env dry-run failed (Forbidden): configmaps \"env\" is forbidden: User \"system:serviceaccount:prod:x\" cannot patch resource"
	res := newWorld(t, []runtime.Object{pod("a", of("a"), crashing), pod("b", of("b"), crashing)}, kustomization("api", "ReconciliationFailed", refused)).
		scan(t, &verdicts{byPod: map[string]*api.InvestigationResult{"a": missesConfig("prod", "env"), "b": missesConfig("prod", "env")}}, Options{})
	if got := groupsOf(res); got != "configmap/prod/env verdict a,b" || res.Groups[0].Root != "kustomization/flux-system/api" || !strings.HasPrefix(res.Groups[0].Next, "repair kustomization/flux-system/api first: ") {
		t.Errorf("got %s %+v", got, res.Groups)
	}
	if text := textOf(res); strings.Contains(text, "belong to none of these") {
		t.Errorf("text = %s", text)
	}
}

func TestDegradedAppIsOnlyANote(t *testing.T) {
	res := newWorld(t, nil, application("web", "Degraded")).scan(t, &verdicts{}, Options{})
	if text := textOf(res); len(res.Items) > 0 || !strings.Contains(text, "nothing is broken") || !strings.Contains(text, "application/argocd/web") {
		t.Errorf("text = %s", text)
	}
}

func TestStateOfUpdates(t *testing.T) {
	st := &State{Seen: map[string]time.Time{}}
	see := func(want string, known int, typed []runtime.Object, custom ...string) {
		t.Helper()
		res := newWorld(t, typed, custom...).scan(t, &verdicts{}, Options{State: st})
		if got := lines(res); got != want || res.Known != known {
			t.Errorf("got %q with %d known, want %q with %d", got, res.Known, want, known)
		}
	}
	const api = "kustomization/flux-system/api"
	see(api, 0, nil, kustomization("api", "BuildFailed", "kustomize build failed: x"))
	see("", 1, nil, kustomization("api", "ReconciliationFailed", "Service/prod/api dry-run failed (Invalid): y"))
	// It goes in now, and its pods do not start.
	health := kustomization("api", "HealthCheckFailed", "timeout waiting for: [Deployment/prod/api status: 'InProgress']")
	see("deployment/prod/api +"+api, 0, []runtime.Object{pod("api-1", of("api"), crashing)}, health)
	// The pods are fine again, and Flux has not looked yet.
	see("", 1, nil, health)
	see("kustomization/flux-system/web", 1, nil, health, kustomization("web", "BuildFailed", "x"))
}

func TestUpdatesAreNotCrowdedOut(t *testing.T) {
	var typed []runtime.Object
	for i := range 10 {
		typed = append(typed, pod(fmt.Sprintf("p%d", i), crashing))
	}
	res := newWorld(t, typed, kustomization("api", "BuildFailed", "x")).scan(t, &verdicts{}, Options{Max: 4})
	if len(res.Items) != 4 || res.Skipped != 7 || !strings.Contains(lines(res), "kustomization/flux-system/api") {
		t.Errorf("%s, %d skipped", lines(res), res.Skipped)
	}
	if text := textOf(res); !strings.Contains(text, "11 problem(s): 10 broken workload(s), 1 failed update(s)") {
		t.Errorf("text = %s", text)
	}
}

func externalSecret(name, status, reason, since string) string {
	return fmt.Sprintf(`
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata: {name: %s, namespace: prod, creationTimestamp: "2026-08-01T08:00:00Z"}
status:
  conditions: [{type: Ready, status: "%s", reason: %s, message: "could not get secret data from provider", lastTransitionTime: "%s"}]
`, name, status, reason, since)
}

// The objects have the conditions of the real operators:
//
//	https://github.com/external-secrets/external-secrets/blob/main/apis/externalsecrets/v1/externalsecret_types.go
//	https://github.com/cloudnative-pg/cloudnative-pg/blob/main/api/v1/cluster_types.go
//	https://github.com/strimzi/strimzi-kafka-operator/blob/main/operator-common/src/main/java/io/strimzi/operator/common/model/StatusUtils.java
//	https://github.com/prometheus-operator/prometheus-operator/blob/main/pkg/apis/monitoring/v1/types.go
//	https://github.com/crossplane/crossplane-runtime/blob/v1.20.0/apis/common/v1/condition.go
//	https://github.com/gardener/gardener/blob/master/docs/concepts/resource-manager.md
//	https://github.com/knative/pkg/blob/main/apis/condition_types.go
func TestWhichCustomResourcesAreNotReady(t *testing.T) {
	object := func(apiVersion, kind, rest string) string {
		return fmt.Sprintf("apiVersion: %s\nkind: %s\nmetadata: {name: x, namespace: prod, creationTimestamp: \"2026-08-01T08:00:00Z\"}\n%s", apiVersion, kind, rest)
	}
	conditions := func(list string) string { return "status:\n  conditions: [" + list + "]\n" }
	const long, fresh = `lastTransitionTime: "2026-09-28T09:00:00Z"`, `lastTransitionTime: "2026-10-01T11:55:00Z"`
	const cnpg, bucket, gardener, knative = "postgresql.cnpg.io/v1", "s3.aws.upbound.io/v1beta1", "resources.gardener.cloud/v1alpha1", "serving.knative.dev/v1"
	for name, c := range map[string]struct{ object, want string }{
		"external secret":           {externalSecret("a", "False", "SecretSyncedError", "2026-09-28T09:00:00Z"), "1 externalsecrets.external-secrets.io SecretSyncedError"},
		"external secret, just now": {externalSecret("a", "False", "SecretSyncedError", "2026-10-01T11:55:00Z"), ""},
		"external secret is synced": {externalSecret("a", "True", "SecretSynced", "2026-09-28T09:00:00Z"), ""},
		"no answer yet":             {externalSecret("a", "Unknown", "x", "2026-09-28T09:00:00Z"), ""},

		"postgres": {object(cnpg, "Cluster", conditions(`{type: Ready, status: "False", reason: ClusterIsNotReady, message: Cluster Is Not Ready, `+long+`}, {type: ContinuousArchiving, status: "True", reason: ContinuousArchivingSuccess, `+long+`}`)),
			"1 clusters.postgresql.cnpg.io ClusterIsNotReady"},
		"postgres sleeps": {strings.Replace(object(cnpg, "Cluster", conditions(`{type: Ready, status: "False", reason: ClusterIsNotReady, `+long+`}`)), "metadata: {", `metadata: {annotations: {cnpg.io/hibernation: "on"}, `, 1), ""},

		"kafka":              {object("kafka.strimzi.io/v1beta2", "Kafka", conditions(`{type: NotReady, status: "True", reason: InvalidResourceException, message: "x", `+long+`}`)), "1 kafkas.kafka.strimzi.io InvalidResourceException"},
		"kafka with warning": {object("kafka.strimzi.io/v1beta2", "Kafka", conditions(`{type: Warning, status: "True", reason: DeprecatedFields, `+long+`}, {type: Ready, status: "True", `+long+`}`)), ""},
		"kafka is paused":    {object("kafka.strimzi.io/v1beta2", "Kafka", conditions(`{type: ReconciliationPaused, status: "True", `+long+`}`)), ""},

		"prometheus misses a replica": {object("monitoring.coreos.com/v1", "Prometheus", conditions(`{type: Available, status: Degraded, reason: SomePodsNotReady, `+long+`}, {type: Reconciled, status: "True", `+long+`}`)), "1 prometheuses.monitoring.coreos.com SomePodsNotReady"},

		"crossplane error": {object(bucket, "Bucket", conditions(`{type: Ready, status: "False", reason: Creating, `+long+`}, {type: Synced, status: "False", reason: ReconcileError, message: "create failed: AccessDenied", `+long+`}`)), "1 buckets.s3.aws.upbound.io ReconcileError"},
		"crossplane creates it": {object(bucket, "Bucket", conditions(`{type: Ready, status: "False", reason: Creating, lastTransitionTime: "2026-10-01T11:30:00Z"}, {type: Synced, status: "True", reason: ReconcileSuccess, lastTransitionTime: "2026-10-01T11:30:00Z"}`)),
			""},
		"crossplane is paused": {object(bucket, "Bucket", conditions(`{type: Synced, status: "False", reason: ReconcilePaused, `+long+`}`)), ""},

		// False is the good answer of ResourcesProgressing.
		"managed resource is fine": {object(gardener, "ManagedResource", conditions(`{type: ResourcesApplied, status: "True", `+long+`}, {type: ResourcesHealthy, status: "True", `+long+`}, {type: ResourcesProgressing, status: "False", reason: ResourcesRolledOut, `+long+`}`)), ""},
		"managed resource":         {object(gardener, "ManagedResource", conditions(`{type: ResourcesApplied, status: "True", `+long+`}, {type: ResourcesHealthy, status: "False", reason: DeploymentUnhealthy, `+long+`}`)), "1 managedresources.resources.gardener.cloud DeploymentUnhealthy"},

		"only information":  {object(knative, "Service", conditions(`{type: Ready, status: "False", severity: Info, reason: X, `+long+`}`)), ""},
		"a run that failed": {object("tekton.dev/v1", "PipelineRun", conditions(`{type: Succeeded, status: "False", reason: Failed, `+long+`}`)), ""},
		"a run that is done": {object("tekton.dev/v1", "PipelineRun", conditions(`{type: Ready, status: "False", reason: PodCompleted, `+long+`}, {type: Succeeded, status: "True", `+long+`}`)),
			""},
		"on its way out": {strings.Replace(externalSecret("a", "False", "X", "2026-09-28T09:00:00Z"), "metadata: {", `metadata: {deletionTimestamp: "2026-10-01T11:00:00Z", finalizers: [x], `, 1), ""},
		"suspended":      {object(bucket, "Bucket", "spec: {suspend: true}\n"+conditions(`{type: Ready, status: "False", reason: X, `+long+`}`)), ""},

		"covered by the routes": {object("cert-manager.io/v1", "Certificate", conditions(`{type: Ready, status: "False", reason: DoesNotExist, `+long+`}`)), ""},
		"issuer":                {object("cert-manager.io/v1", "Issuer", conditions(`{type: Ready, status: "False", reason: ErrRegisterACMEAccount, `+long+`}`)), "1 issuers.cert-manager.io ErrRegisterACMEAccount"},

		"good and bad words for the same": {object(bucket, "Bucket", conditions(`{type: Degraded, status: "False", `+long+`}, {type: Stalled, status: "False", `+long+`}, {type: Failed, status: "False", `+long+`}, {type: Progressing, status: "False", `+long+`}, {type: Paused, status: "False", `+long+`}`)), ""},
		"degraded":                        {object(bucket, "Bucket", conditions(`{type: Degraded, status: "True", reason: Broken, `+long+`}`)), "1 buckets.s3.aws.upbound.io Broken"},
		"no time, an old object":          {object(bucket, "Bucket", conditions(`{type: Ready, status: "False", reason: X}`)), "1 buckets.s3.aws.upbound.io X"},
		"degraded for a moment":           {object(bucket, "Bucket", conditions(`{type: Degraded, status: "True", reason: Broken, `+fresh+`}`)), ""},
		"no status":                       {object(bucket, "Bucket", ""), ""},
	} {
		t.Run(name, func(t *testing.T) {
			res := newWorld(t, nil, c.object).scan(t, &verdicts{}, Options{})
			if got := lines(res); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestManyObjectsAreOneLine(t *testing.T) {
	var objs []string
	for i := range 47 {
		objs = append(objs, externalSecret(fmt.Sprintf("s%02d", i), "False", "SecretSyncedError", fmt.Sprintf("2026-09-28T09:%02d:00Z", i)))
	}
	objs = append(objs, externalSecret("other", "False", "InvalidStoreRef", "2026-09-30T09:00:00Z"))
	res := newWorld(t, nil, objs...).scan(t, &verdicts{}, Options{})
	if got := lines(res); got != "47 externalsecrets.external-secrets.io SecretSyncedError; 1 externalsecrets.external-secrets.io InvalidStoreRef" {
		t.Fatalf("got %s", got)
	}
	first := res.Items[0]
	if first.Since == nil || first.Since.Format(time.RFC3339) != "2026-09-28T09:00:00Z" || len(first.Objects.Examples) != maxExamples || first.Who.Side != model.SideUnclear {
		t.Errorf("first = %+v", first)
	}
	text := textOf(res)
	for _, want := range []string{"2 problem(s): 2 kind(s) of custom resources", "47 externalsecrets.external-secrets.io are not ready (SecretSyncedError): could not get secret data",
		"the first one since 2026-09-28 09:00 UTC (3 days)", "such as externalsecret/prod/s00, ", "details: kubectl describe externalsecrets.external-secrets.io s00 -n prod"} {
		if !strings.Contains(text, want) {
			t.Errorf("text misses %q:\n%s", want, text)
		}
	}
	b, _ := json.Marshal(res)
	for _, want := range []string{`"type":"custom-resource"`, `"count":47`, `"custom_resources":{"kinds":11,"objects":48}`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("json misses %s:\n%s", want, b)
		}
	}
}

func TestStateOfCustomResources(t *testing.T) {
	st := &State{Seen: map[string]time.Time{}}
	see := func(want string, known int, objs ...string) {
		t.Helper()
		res := newWorld(t, nil, objs...).scan(t, &verdicts{}, Options{State: st})
		if got := lines(res); got != want || res.Known != known {
			t.Errorf("got %q with %d known, want %q with %d", got, res.Known, want, known)
		}
	}
	const kind, long = "externalsecrets.external-secrets.io ", "2026-09-28T09:00:00Z"
	see("1 "+kind+"SecretSyncedError", 0, externalSecret("a", "False", "SecretSyncedError", long))
	see("", 1, externalSecret("a", "False", "SecretSyncedError", long))
	see("", 1, externalSecret("a", "False", "InvalidStoreRef", long)) // another reason, the same object
	see("1 "+kind+"InvalidStoreRef", 1, externalSecret("a", "False", "InvalidStoreRef", long), externalSecret("b", "False", "InvalidStoreRef", long))
}

func child(apiVersion, kind, name, ownerVersion, ownerKind, ownerName, conditions string) string {
	return fmt.Sprintf(`
apiVersion: %s
kind: %s
metadata: {name: %s, namespace: prod, creationTimestamp: "2026-08-01T08:00:00Z", ownerReferences: [{apiVersion: %s, kind: %s, name: %s, uid: u, controller: true}]}
status: {conditions: [%s]}
`, apiVersion, kind, name, ownerVersion, ownerKind, ownerName, conditions)
}

func TestOwnersAndTheirParts(t *testing.T) {
	const serving = "serving.knative.dev/v1"
	notReady := `{type: Ready, status: "False", reason: RevisionFailed, lastTransitionTime: "2026-09-28T09:00:00Z"}`
	service := func(status string) string {
		return "apiVersion: " + serving + "\nkind: Service\nmetadata: {name: web, namespace: prod}\nstatus: {conditions: [{type: Ready, status: \"" + status + "\", reason: RevisionMissing, lastTransitionTime: \"2026-09-28T09:00:00Z\"}]}\n"
	}
	revision := child(serving, "Revision", "web-1", serving, "Service", "web", notReady)
	if got := lines(newWorld(t, nil, service("True"), revision).scan(t, &verdicts{}, Options{})); got != "" {
		t.Errorf("an old revision of a ready service: %s", got)
	}
	if got := lines(newWorld(t, nil, service("False"), revision).scan(t, &verdicts{}, Options{})); got != "1 revisions.serving.knative.dev RevisionFailed" {
		t.Errorf("the revision is the reason: %s", got)
	}
}

func TestCustomResourceBehindABrokenWorkload(t *testing.T) {
	notReady := `{type: Ready, status: "False", reason: ClusterIsNotReady, lastTransitionTime: "2026-09-28T09:00:00Z"}`
	postgres := "apiVersion: postgresql.cnpg.io/v1\nkind: Cluster\nmetadata: {name: pg, namespace: prod}\nstatus: {conditions: [" + notReady + "]}\n"
	other := strings.Replace(postgres, "name: pg,", "name: pg2,", 1)
	res := newWorld(t, []runtime.Object{pod("pg-1", owner("Cluster", "pg"), crashing)}, postgres, other).scan(t, &verdicts{}, Options{})
	if got := lines(res); got != "cluster/prod/pg +cluster/prod/pg; 1 clusters.postgresql.cnpg.io ClusterIsNotReady" {
		t.Errorf("pods of the resource itself: %s", got)
	}

	yes := true
	deployment := &appsv1.Deployment{ObjectMeta: meta("prom", 24*time.Hour), Status: appsv1.DeploymentStatus{Replicas: 1}}
	deployment.OwnerReferences = []metav1.OwnerReference{{APIVersion: "monitoring.coreos.com/v1", Kind: "Prometheus", Name: "main", Controller: &yes}}
	prometheus := "apiVersion: monitoring.coreos.com/v1\nkind: Prometheus\nmetadata: {name: main, namespace: prod}\nstatus: {conditions: [{type: Available, status: \"False\", reason: NoPodReady, lastTransitionTime: \"2026-09-28T09:00:00Z\"}]}\n"
	res = newWorld(t, []runtime.Object{deployment, pod("prom-1", of("prom"), crashing)}, prometheus).scan(t, &verdicts{}, Options{})
	if got := lines(res); got != "deployment/prod/prom +prometheus/prod/main" {
		t.Errorf("a workload of the resource: %s", got)
	}

	v := &verdicts{byPod: map[string]*api.InvestigationResult{"api-1": verdict(model.SevHigh, 0.9, model.CatCustomResource,
		"Secret db is missing, because ExternalSecret db, which should provide it, is not ready: SecretSyncedError")}}
	res = newWorld(t, []runtime.Object{pod("api-1", of("api"), crashing)}, externalSecret("db", "False", "SecretSyncedError", "2026-09-28T09:00:00Z"),
		externalSecret("db-2", "False", "SecretSyncedError", "2026-09-28T09:00:00Z")).scan(t, v, Options{})
	if got := lines(res); got != "deployment/prod/api +externalsecret/prod/db; 1 externalsecrets.external-secrets.io SecretSyncedError" {
		t.Errorf("the verdict names it: %s", got)
	}

	res = newWorld(t, nil, postgres, kustomization("api", "HealthCheckFailed", "timeout waiting for: [Cluster/prod/pg status: 'InProgress']")).scan(t, &verdicts{}, Options{})
	if got := lines(res); got != "1 clusters.postgresql.cnpg.io ClusterIsNotReady +kustomization/flux-system/api" {
		t.Errorf("an update waits for it: %s", got)
	}
}

func TestSettingsForConditions(t *testing.T) {
	archive := "apiVersion: postgresql.cnpg.io/v1\nkind: Cluster\nmetadata: {name: pg, namespace: prod}\nstatus: {conditions: [{type: Ready, status: \"True\"}, {type: ContinuousArchiving, status: \"False\", reason: ContinuousArchivingFailing, lastTransitionTime: \"2026-09-28T09:00:00Z\"}]}\n"
	secret := externalSecret("a", "False", "SecretSyncedError", "2026-10-01T11:40:00Z")
	for name, c := range map[string]struct {
		custom Conditions
		want   string
	}{
		"default":            {Conditions{}, "1 externalsecrets.external-secrets.io SecretSyncedError"},
		"another type":       {Conditions{Bad: map[string]string{"ContinuousArchiving": "False"}}, "1 clusters.postgresql.cnpg.io ContinuousArchivingFailing; 1 externalsecrets.external-secrets.io SecretSyncedError"},
		"one kind":           {Conditions{Bad: map[string]string{"ExternalSecret/Ready": "ignore"}}, ""},
		"another kind":       {Conditions{Bad: map[string]string{"Bucket/Ready": "ignore"}}, "1 externalsecrets.external-secrets.io SecretSyncedError"},
		"a kind left out":    {Conditions{Ignore: []string{"*.external-secrets.io"}}, ""},
		"a longer time":      {Conditions{Grace: time.Hour}, ""},
		"nothing is read":    {Conditions{Ignore: []string{"*"}}, ""},
		"only the full name": {Conditions{Ignore: []string{"externalsecrets"}}, "1 externalsecrets.external-secrets.io SecretSyncedError"},
	} {
		if got := lines(newWorld(t, nil, archive, secret).scan(t, &verdicts{}, Options{Custom: c.custom})); got != c.want {
			t.Errorf("%s: got %s, want %s", name, got, c.want)
		}
	}
	for _, c := range []Conditions{{Bad: map[string]string{"Ready": "maybe"}}, {Ignore: []string{"[x"}}} {
		if c.Check() == nil {
			t.Errorf("%+v is accepted", c)
		}
	}
	if err := (Conditions{Bad: map[string]string{"Ready": "false"}, Ignore: []string{"*.x.io"}}).Check(); err != nil {
		t.Error(err)
	}
}

func TestKindsThatMayNotBeRead(t *testing.T) {
	w := newWorld(t, nil, externalSecret("a", "False", "SecretSyncedError", "2026-09-28T09:00:00Z"))
	refuse(w.dyn, func(resource, _ string) bool { return resource != "externalsecrets" })
	res := w.scan(t, &verdicts{}, Options{})
	if lines(res) != "1 externalsecrets.external-secrets.io SecretSyncedError" || len(res.CustomResources.NotAllowed) != 10 {
		t.Errorf("%s, %+v", lines(res), res.CustomResources)
	}
	if text := textOf(res); strings.Count(text, "this account may not read 10 kind(s) of custom resources") != 1 {
		t.Errorf("text = %s", text)
	}

	// With the answer of the API server, nobody asks for what is refused.
	w = newWorld(t, nil, externalSecret("a", "False", "SecretSyncedError", "2026-09-28T09:00:00Z"))
	w.client.PrependReactor("create", "selfsubjectrulesreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.SelfSubjectRulesReview{Status: authv1.SubjectRulesReviewStatus{ResourceRules: []authv1.ResourceRule{
			{Verbs: []string{"get", "list"}, APIGroups: []string{"external-secrets.io"}, Resources: []string{"*"}}}}}, nil
	})
	if res = w.scan(t, &verdicts{}, Options{}); len(res.CustomResources.NotAllowed) != 10 || res.CustomResources.Kinds != 1 {
		t.Errorf("%+v", res.CustomResources)
	}
	for _, a := range w.dyn.Actions() {
		if a.GetResource().Resource == "kafkas" {
			t.Error("asked for a kind that the rules refuse")
		}
	}
}

func TestLimitsAreNamed(t *testing.T) {
	defer func(a, b int) { maxPerKind, maxCustom = a, b }(maxPerKind, maxCustom)
	maxPerKind = 1
	w := newWorld(t, nil)
	pages := 0
	w.dyn.PrependReactor("list", "externalsecrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		pages++
		l := &unstructured.UnstructuredList{Object: map[string]any{"apiVersion": "external-secrets.io/v1", "kind": "ExternalSecretList"}, Items: make([]unstructured.Unstructured, 1)}
		l.Items[0].Object = map[string]any{"apiVersion": "external-secrets.io/v1", "kind": "ExternalSecret", "metadata": map[string]any{"name": "a", "namespace": "prod"}}
		l.SetContinue("more")
		return true, l, nil
	})
	res := w.scan(t, &verdicts{}, Options{})
	if text := textOf(res); pages != 1 || !strings.Contains(text, "not all custom resources were read: only the first 1 of externalsecrets.external-secrets.io") {
		t.Errorf("%d pages, text = %s", pages, text)
	}
	maxPerKind, maxCustom = 2000, 0
	if text := textOf(newWorld(t, nil).scan(t, &verdicts{}, Options{})); !strings.Contains(text, "it stopped after 0 objects") {
		t.Errorf("text = %s", text)
	}
}

func TestScanThatCannotAskForTheKinds(t *testing.T) {
	res, err := Run(context.Background(), fake.NewClientset(pod("a")), &verdicts{}, Options{Now: now})
	if err != nil || strings.Join(res.NotCovered[:3], ", ") != "Flux, Argo CD, custom resources" {
		t.Errorf("without a dynamic client: %v, %v", res.NotCovered, err)
	}
	w := newWorld(t, []runtime.Object{pod("a")})
	w.client.PrependReactor("get", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("no answer")
	})
	if res := w.scan(t, &verdicts{}, Options{}); !strings.Contains(textOf(res), "could not be read: Flux, Argo CD and custom resources") {
		t.Errorf("without discovery: %s", textOf(res))
	}
}

func TestMarkdownOfUpdates(t *testing.T) {
	v := &verdicts{byPod: map[string]*api.InvestigationResult{"api": verdict(model.SevHigh, 0.86, model.CatFailedUpdate, "Flux cannot build the manifests")}}
	res := newWorld(t, nil, kustomization("api", "BuildFailed", "x")).scan(t, v, Options{})
	var md bytes.Buffer
	res.Markdown(&md, func(s string) string { return s })
	if !strings.Contains(md.String(), "## 1 problem(s): 1 failed update(s)") || !strings.Contains(md.String(), "Flux cannot build the manifests (86%). Since 2026-09-28 09:00 UTC (3 days)") {
		t.Errorf("markdown = %s", &md)
	}
}

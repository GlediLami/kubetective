package scan

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The incidents with a number are from the blind test of v1.7, hack/live/blind/third.
// The objects have the status that the controllers wrote there.

func at(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }

func withKinds(t *testing.T, more ...[3]string) {
	t.Helper()
	before := installed
	installed = append(slices.Clone(installed), more...)
	t.Cleanup(func() { installed = before })
}

func earlyLines(r *Result) string {
	var out []string
	for _, it := range r.TooEarly {
		out = append(out, it.Target.String())
	}
	return strings.Join(out, "; ")
}

func release(conditions string) string {
	return `
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: storefront, namespace: prod, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {interval: 30m, chart: {spec: {chart: podinfo, version: 6.16.0, sourceRef: {kind: HelmRepository, name: charts}}}}
status:
  conditions: [` + conditions + `]
  history: [{name: storefront, namespace: prod, version: 2, status: failed, chartVersion: 6.16.0}, {name: storefront, namespace: prod, version: 1, status: deployed, chartVersion: 6.16.0}]
`
}

func condition(typ, status, reason, message string, d time.Duration) string {
	return fmt.Sprintf("{type: %s, status: %q, reason: %s, message: %q, lastTransitionTime: %q}", typ, status, reason, message, at(d))
}

const (
	helmTimeout = "Helm upgrade failed for release prod/storefront with chart podinfo@6.16.0: context deadline exceeded"
	immutable   = `Deployment/prod/podinfo dry-run failed (Invalid): Deployment.apps "podinfo" is invalid: spec.selector: Invalid value: {"matchLabels":{"team":"loyalty"}}: field is immutable`
	noBranch    = `failed to checkout and determine revision: unable to clone 'https://github.com/stefanprodan/podinfo': couldn't find remote ref "refs/heads/release-7"`
)

func failingFor(name, reason, message string, d time.Duration) string {
	return strings.Replace(kustomization(name, reason, message), "2026-09-28T09:00:00Z", at(d), 1)
}

func source(name, ready string) string {
	return fmt.Sprintf(`
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: %s, namespace: flux-system, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {interval: 1m, url: "https://github.com/stefanprodan/podinfo"}
status: {artifact: {revision: "main@sha1:aaa"}, conditions: [%s]}
`, name, ready)
}

// checking is a Kustomization whose health checks run. aaa went in before.
func checking(attempted string) string {
	return fmt.Sprintf(`
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: x, namespace: flux-system, creationTimestamp: "2026-08-01T08:00:00Z"}
status: {lastAppliedRevision: "main@sha1:aaa", lastAttemptedRevision: %q, conditions: [%s]}
`, attempted, condition("Ready", "Unknown", "Progressing", "Running health checks for revision "+attempted+" with a timeout of 4m30s", time.Minute))
}

const applied = `
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: status-page, namespace: flux-system, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {interval: 5m, sourceRef: {kind: GitRepository, name: status-page}}
status: {lastAppliedRevision: "main@sha1:aaa", conditions: [{type: Ready, status: "True", reason: ReconciliationSucceeded, lastTransitionTime: "2026-10-01T11:00:00Z"}]}
`

func app(operation string) string {
	return `
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata: {name: billing, namespace: argocd, creationTimestamp: "2026-08-01T08:00:00Z"}
spec: {destination: {server: "https://kubernetes.default.svc", namespace: billing}, syncPolicy: {automated: {prune: true}}}
status:
  health: {status: Healthy}
  sync: {status: OutOfSync, revision: 7c1e0b94}
  operationState: {` + operation + `}
`
}

// A failure of the last minutes was held back without a word, and the scan said that
// nothing is broken: incidents 06, 12, 16 and 22.
func TestYoungFailuresOfUpdates(t *testing.T) {
	const ks = "kustomization/flux-system/"
	for name, c := range map[string]struct {
		custom []string
		broken string // at once, because no retry repairs it
		early  string // with a word that it is too early
		say    string
	}{
		"06: rolled back": {[]string{release(condition("Ready", "False", "RollbackSucceeded", "Helm rollback to previous release prod/storefront.v1 succeeded", time.Minute) + "," +
			condition("Released", "False", "UpgradeFailed", helmTimeout, 2*time.Minute) + "," + condition("Remediated", "True", "RollbackSucceeded", "Helm rollback succeeded", time.Minute))},
			"helmrelease/prod/storefront", "", ""},
		"12: immutable field": {[]string{failingFor("loyalty", "ReconciliationFailed", immutable, 2*time.Minute)}, ks + "loyalty", "", ""},
		"16: the sync ended": {[]string{app(fmt.Sprintf(`phase: Failed, message: "one or more synchronization tasks completed unsuccessfully (retried 2 times).", startedAt: %q, finishedAt: %q, syncResult: {revision: 7c1e0b94}`, at(3*time.Minute), at(time.Minute)))},
			"application/argocd/billing", "", ""},
		"22: missing branch": {[]string{applied, source("status-page", condition("Ready", "False", "GitOperationFailed", noBranch, 2*time.Minute)+","+condition("FetchFailed", "True", "GitOperationFailed", noBranch, 2*time.Minute))},
			"gitrepository/flux-system/status-page <" + ks + "status-page", "", ""},
		"build error":  {[]string{failingFor("x", "BuildFailed", "kustomize build failed: accumulating resources: no such file", time.Minute)}, ks + "x", "", ""},
		"no right":     {[]string{failingFor("x", "ReconciliationFailed", `configmaps "a" is forbidden: User "system:serviceaccount:prod:x" cannot patch resource "configmaps"`, time.Minute)}, ks + "x", "", ""},
		"flux gave up": {[]string{release(condition("Ready", "False", "UpgradeFailed", helmTimeout, time.Minute) + "," + condition("Stalled", "True", "RetriesExceeded", "Failed to upgrade after 1 attempt(s)", time.Minute))}, "helmrelease/prod/storefront", "", ""},

		"one timeout":        {[]string{release(condition("Ready", "False", "UpgradeFailed", helmTimeout, 2*time.Minute))}, "", "helmrelease/prod/storefront", "began to fail 2 minutes ago, too early to say: The update ran into its timeout"},
		"health check":       {[]string{failingFor("x", "HealthCheckFailed", "health check failed after 30s: timeout waiting for: [Deployment/prod/x status: 'InProgress']", 90*time.Second)}, "", ks + "x", "began to fail 1 minute ago, too early to say: The update was applied, and deployment/prod/x does not get healthy"},
		"waits for another":  {[]string{failingFor("x", "DependencyNotReady", "dependency 'flux-system/infra' is not ready", 20*time.Second)}, "", ks + "x", "began to fail less than a minute ago, too early to say: This update waits for kustomization/flux-system/infra"},
		"the source is slow": {[]string{applied, source("status-page", condition("Ready", "False", "GitOperationFailed", "dial tcp: i/o timeout", 2*time.Minute))}, "", "gitrepository/flux-system/status-page", "holds back: " + ks + "status-page"},
		"a sync goes in":     {[]string{app(fmt.Sprintf(`phase: Running, message: "waiting for healthy state of apps/Deployment/api", startedAt: %q`, at(3*time.Minute)))}, "", "application/argocd/billing", "began to go in 3 minutes ago, too early to say: waiting for healthy state of apps/Deployment/api"},
		"a release goes in":  {[]string{release(condition("Ready", "Unknown", "Progressing", "Running 'upgrade' action with timeout of 5m0s", time.Minute))}, "", "helmrelease/prod/storefront", "began to go in 1 minute ago"},

		"new manifests go in":        {[]string{checking("main@sha1:bbb")}, "", ks + "x", "began to go in 1 minute ago"},
		"the check of each interval": {[]string{checking("main@sha1:aaa")}, "", "", ""},
		"all is well":                {[]string{applied, source("status-page", condition("Ready", "True", "Succeeded", "stored artifact", time.Minute))}, "", "", ""},
		"a retry of a good one":      {[]string{strings.Replace(applied, `status: "True", reason: ReconciliationSucceeded`, `status: Unknown, reason: Progressing, message: "Reconciliation in progress"`, 1), source("status-page", "")}, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorld(t, nil, c.custom...).scan(t, &verdicts{}, Options{})
			text := textOf(r)
			if got := lines(r); got != c.broken {
				t.Errorf("broken: %q, want %q", got, c.broken)
			}
			if got := earlyLines(r); got != c.early || !strings.Contains(text, c.say) {
				t.Errorf("too early: %q, want %q and %q in\n%s", got, c.early, c.say, text)
			}
			if quiet := strings.Contains(text, "nothing is broken"); quiet != (c.broken+c.early == "") {
				t.Errorf("nothing is broken = %v in\n%s", quiet, text)
			}
		})
	}
}

// The same rule for everything else that gets some time.
func TestWhatIsTooEarlyIsNamed(t *testing.T) {
	one := int32(1)
	meta := func(name string, age time.Duration) metav1.ObjectMeta {
		return metav1.ObjectMeta{Namespace: "prod", Name: name, CreationTimestamp: ago(age)}
	}
	certificate := func(age time.Duration, status string) string {
		return fmt.Sprintf("apiVersion: cert-manager.io/v1\nkind: Certificate\nmetadata: {name: web, namespace: prod, creationTimestamp: %q}\nspec: {secretName: web-tls}\nstatus: {%s}\n", at(age), status)
	}
	for name, c := range map[string]struct {
		typed  []runtime.Object
		custom []string
		early  string
		say    string
	}{
		"pod that starts":          {[]runtime.Object{pod("a", of("web"), notReadySince(30*time.Second))}, nil, "deployment/prod/web", "began to start less than a minute ago, too early to say. Pod a is NotReady"},
		"next to a pod that is up": {[]runtime.Object{pod("a", of("web"), notReadySince(30*time.Second)), pod("b", of("web"))}, nil, "deployment/prod/web", "Pod a"},
		"deployment without pods":  {[]runtime.Object{&appsv1.Deployment{ObjectMeta: meta("web", 20*time.Second), Spec: appsv1.DeploymentSpec{Replicas: &one}}}, nil, "deployment/prod/web", "It has no pods yet"},
		"load balancer":            {[]runtime.Object{&corev1.Service{ObjectMeta: meta("lb", time.Minute), Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer}}}, nil, "service/prod/lb", "It has no external address yet"},
		"custom resource":          {nil, []string{externalSecret("db", "False", "SecretSyncedError", at(4*time.Minute))}, "externalsecret/prod/db", "began to fail 4 minutes ago, too early to say: externalsecret/prod/db is not ready (SecretSyncedError)"},
		"custom resource, new":     {nil, []string{externalSecret("db", "False", "Creating", at(40*time.Minute))}, "externalsecret/prod/db", "began to start 40 minutes ago, too early to say"},
		"certificate":              {nil, []string{certificate(3*time.Minute, `conditions: [{type: Ready, status: "False", reason: DoesNotExist}]`)}, "certificate/prod/web", "was created 3 minutes ago, too early to say. cert-manager has not issued it yet"},
		"renewal": {nil, []string{certificate(60*24*time.Hour, fmt.Sprintf(`notBefore: %q, notAfter: %q, renewalTime: %q, conditions: [{type: Ready, status: "True"}]`, at(60*24*time.Hour), at(-30*24*time.Hour), at(5*time.Minute)))},
			"certificate/prod/web", "its renewal was due 5 minutes ago, too early to say. The certificate still works"},
		"ready":           {[]runtime.Object{pod("a", of("web"))}, []string{externalSecret("db", "True", "SecretSynced", at(time.Minute))}, "", ""},
		"a job that runs": {[]runtime.Object{&batchv1.Job{ObjectMeta: meta("import", 10*time.Second)}, pod("i", owner("Job", "import"))}, nil, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorld(t, c.typed, c.custom...).scan(t, &verdicts{}, Options{})
			text := textOf(r)
			if got := earlyLines(r); len(r.Items)+len(r.Risks) > 0 || got != c.early || !strings.Contains(text, c.say) {
				t.Errorf("%q, broken %q, risks %+v in\n%s", got, lines(r), r.Risks, text)
			}
			if strings.Contains(text, "nothing is broken") != (c.early == "") {
				t.Errorf("first line of\n%s", text)
			}
			var md bytes.Buffer
			r.Markdown(&md, func(s string) string { return s })
			if strings.Contains(md.String(), "Nothing is broken") != (c.early == "") || !strings.Contains(md.String(), c.early) {
				t.Errorf("markdown:\n%s", &md)
			}
			b, _ := json.Marshal(r)
			if strings.Contains(string(b), `"too_early":[{`) != (c.early != "") || r.WorthPosting() {
				t.Errorf("json: %s", b)
			}
		})
	}
}

// What was held back is no news for a chat yet, and it has to be when it is old.
func TestHeldBackFailureIsReportedLater(t *testing.T) {
	st := &State{Seen: map[string]time.Time{}}
	const health = "health check failed after 30s: timeout waiting for: [Deployment/prod/api status: 'InProgress']"
	failing := []runtime.Object{pod("api-1", of("api"), crashing)}
	see := func(typed []runtime.Object, age time.Duration, want, early string) {
		t.Helper()
		r := newWorld(t, typed, failingFor("api", "HealthCheckFailed", health, age), externalSecret("db", "False", "SecretSyncedError", at(2*age))).scan(t, &verdicts{}, Options{State: st})
		if lines(r) != want || earlyLines(r) != early || r.WorthPosting() != (want != "") {
			t.Errorf("after %s: %q, too early %q, post %v", age, lines(r), earlyLines(r), r.WorthPosting())
		}
	}
	see(nil, time.Minute, "", "kustomization/flux-system/api; externalsecret/prod/db")
	// A broken workload explains the young failure. When only the update is left, it is new.
	see(failing, 2*time.Minute, "deployment/prod/api +kustomization/flux-system/api", "externalsecret/prod/db")
	see(nil, 6*time.Minute, "kustomization/flux-system/api; 1 externalsecrets.external-secrets.io SecretSyncedError", "")
	see(nil, 7*time.Minute, "", "")
}

// A young part of an object must not hide that the object fails for days.
func TestYoungPartDoesNotHideAnOldFault(t *testing.T) {
	cond := func(d time.Duration) string {
		return fmt.Sprintf(`{type: Ready, status: "False", reason: NotReady, lastTransitionTime: %q}`, at(d))
	}
	parent := child("kafka.strimzi.io/v1beta2", "Kafka", "main", "", "", "", cond(72*time.Hour))
	part := child("core.strimzi.io/v1beta2", "StrimziPodSet", "main-0", "kafka.strimzi.io/v1beta2", "Kafka", "main", cond(time.Minute))
	r := newWorld(t, nil, parent, part).scan(t, &verdicts{}, Options{})
	if got := lines(r); got != "1 kafkas.kafka.strimzi.io NotReady" {
		t.Errorf("got %q", got)
	}
}

// Incident 16: the hook and the sync are one problem.
func TestFailedHookNamesTheSync(t *testing.T) {
	failed := func(kind, name string) string {
		return app(fmt.Sprintf(`phase: Failed, message: "one or more synchronization tasks completed unsuccessfully (retried 2 times).", startedAt: %q, finishedAt: %q, retryCount: 2,
    syncResult: {revision: 7c1e0b94, resources: [{group: batch, version: v1, kind: %s, namespace: billing, name: %s, hookType: PreSync, hookPhase: Failed, syncPhase: PreSync, message: Job has reached the specified backoff limit}]}`, at(3*time.Minute), at(time.Minute), kind, name))
	}
	hook := func(name string) runtime.Object {
		j := job(name, "", 3*time.Minute, true)
		j.Namespace = "billing"
		return j
	}
	helm := release(condition("Ready", "False", "UpgradeFailed", "Helm upgrade failed for release prod/storefront with chart podinfo@6.16.0: pre-upgrade hooks failed: 1 error occurred:\n\t* job migrate failed: BackoffLimitExceeded\n\n", 10*time.Minute))
	for name, c := range map[string]struct {
		typed  []runtime.Object
		custom string
		want   string
		say    string
	}{
		"16: the Job is there":  {[]runtime.Object{hook("billing-schema")}, failed("Job", "billing-schema"), "job/billing/billing-schema", "it is the PreSync hook of application/argocd/billing, so that update failed"},
		"the hook was deleted":  {nil, failed("Job", "billing-schema"), "application/argocd/billing", ""},
		"another Job failed":    {[]runtime.Object{hook("report")}, failed("Job", "billing-schema"), "application/argocd/billing; job/billing/report", ""},
		"a hook of a release":   {[]runtime.Object{job("migrate", "", 3*time.Minute, true)}, helm, "job/prod/migrate", "it is the pre-upgrade hook of helmrelease/prod/storefront, so that update failed"},
		"release, hook is gone": {nil, helm, "helmrelease/prod/storefront", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorld(t, c.typed, c.custom).scan(t, &verdicts{}, Options{})
			if got := lines(r); got != c.want || !strings.Contains(textOf(r), c.say) {
				t.Errorf("got %q, want %q and %q in\n%s", got, c.want, c.say, textOf(r))
			}
		})
	}
}

// Incident 02: a phase and a message, and no conditions.
func TestPhasesWithoutConditions(t *testing.T) {
	withKinds(t, [3]string{"messaging.acme.example/v1", "brokers", "Broker"})
	for name, c := range map[string]struct{ status, want string }{
		"02: failed":                {`observedGeneration: 1, phase: Failed, message: "upgrade from 3.11 to 3.13 is not supported, upgrade to 3.12 first", currentVersion: "3.11"`, "(Failed): upgrade from 3.11 to 3.13 is not supported, upgrade to 3.12 first"},
		"02: an old error":          {`observedGeneration: 1, phase: Running, currentVersion: "3.11", lastError: "connection reset by peer while reading node stats"`, ""},
		"percona":                   {`state: error, message: ["create users: secret not found"]`, "(error): create users: secret not found"},
		"zalando":                   {`PostgresClusterStatus: UpdateFailed`, "(UpdateFailed)"},
		"elastic":                   {`phase: Ready, health: red`, "(red)"},
		"velero, this morning":      {`phase: PartiallyFailed, completionTimestamp: "2026-10-01T09:00:00Z", failureReason: "no space"`, "(PartiallyFailed): no space"},
		"velero, last month":        {`phase: Failed, completionTimestamp: "2026-09-01T09:00:00Z"`, ""},
		"a good condition":          {`phase: Failed, conditions: [{type: Ready, status: "True"}]`, ""},
		"an unknown condition":      {`phase: Failed, conditions: [{type: Observed, status: "True"}]`, "(Failed)"},
		"failover":                  {`phase: "Failing over"`, ""},
		"failed over":               {`phase: FailedOver`, ""},
		"no error":                  {`state: NoError`, ""},
		"recovers":                  {`phase: RecoveringFromFailure`, ""},
		"part of a word":            {`phase: Terrorless`, ""},
		"a sentence of cloudnative": {`phase: "Cluster in healthy state"`, ""},
		"elastic, yellow":           {`phase: Ready, health: yellow`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			object := func(created string) string {
				return fmt.Sprintf("apiVersion: messaging.acme.example/v1\nkind: Broker\nmetadata: {name: events, namespace: prod, creationTimestamp: %q}\nstatus: {%s}\n", created, c.status)
			}
			r := newWorld(t, nil, object("2026-08-01T08:00:00Z")).scan(t, &verdicts{}, Options{})
			if text := textOf(r); (len(r.Items) == 1) != (c.want != "") || !strings.Contains(text, c.want) {
				t.Errorf("want %q in\n%s", c.want, text)
			}
			off := Options{Custom: Conditions{Bad: map[string]string{"Broker/phase": "ignore", "state": "ignore", "health": "ignore", "PostgresClusterStatus": "ignore"}}}
			if r := newWorld(t, nil, object("2026-08-01T08:00:00Z")).scan(t, &verdicts{}, off); len(r.Items) != 0 {
				t.Errorf("ignored: %s", lines(r))
			}
		})
	}
	fresh := newWorld(t, nil, fmt.Sprintf("apiVersion: messaging.acme.example/v1\nkind: Broker\nmetadata: {name: events, namespace: prod, creationTimestamp: %q}\nstatus: {phase: Error}\n", at(time.Minute))).scan(t, &verdicts{}, Options{})
	if len(fresh.Items) != 0 || earlyLines(fresh) != "broker/prod/events" {
		t.Errorf("%s, too early %s", lines(fresh), earlyLines(fresh))
	}
}

// Incident 10: the owner of the bucket cannot give a right to the account of the operator.
func TestOperatorWithoutRights(t *testing.T) {
	for name, c := range map[string]struct {
		message string
		side    model.Side
		next    string
	}{
		"10: a user":            {"create failed: AccessDenied: user platform-provisioner is not authorized to perform s3:CreateBucket", model.SideSetup, "give platform-provisioner the right s3:CreateBucket"},
		"aws role":              {"AccessDenied: User: arn:aws:sts::1:assumed-role/crossplane/x is not authorized to perform: s3:CreateBucket on resource: arn:aws:s3:::x", model.SideSetup, "the right s3:CreateBucket"},
		"google":                {"googleapi: Error 403: provider@acme.iam.gserviceaccount.com does not have storage.buckets.create access to the Google Cloud project., forbidden", model.SideSetup, "provider@acme.iam.gserviceaccount.com the right storage.buckets.create"},
		"azure":                 {"AuthorizationFailed: The client '1f' with object id '1f' does not have authorization to perform action 'Microsoft.Storage/write' over scope '/x'", model.SideSetup, "the right Microsoft.Storage/write"},
		"kubernetes":            {`secrets is forbidden: User "system:serviceaccount:operators:db" cannot create resource "secrets" in API group ""`, model.SideSetup, "the right create resource secrets"},
		"an account next to it": {`secrets is forbidden: User "system:serviceaccount:prod:shop" cannot create resource "secrets" in API group ""`, model.SideUnclear, "read the status and the events of"},
		"nobody is named":       {"create failed: AccessDenied: Access Denied", model.SideUnclear, "read the status and the events of"},
		"a wrong password":      {"password authentication failed for user shop", model.SideUnclear, "read the status and the events of"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWorld(t, nil, fmt.Sprintf(`
apiVersion: s3.aws.upbound.io/v1beta1
kind: Bucket
metadata: {name: exports, namespace: prod, creationTimestamp: "2026-08-01T08:00:00Z"}
status: {conditions: [%s, {type: Ready, status: "False", reason: Creating, lastTransitionTime: %q}]}
`, condition("Synced", "False", "ReconcileError", c.message, 15*time.Minute), at(15*time.Minute))).scan(t, &verdicts{}, Options{})
			if len(r.Items) != 1 || r.Items[0].Who.Side != c.side || !strings.Contains(r.Items[0].Next, c.next) {
				t.Errorf("%+v", r.Items)
			}
		})
	}
}

// Every item has a next step, and a channel gets it without log text.
func TestNextStepOfAnItem(t *testing.T) {
	const quote = `"ERROR: password reset for jane failed"`
	res := verdict(model.SevHigh, 0.9, model.CatCrashLoop, "it exits: "+quote)
	res.Hypotheses[0].ClaimNoLog = "it exits"
	res.Hypotheses[0].Score.Lines = []model.ScoreLine{{Label: "log: " + quote, Delta: 10, Log: true}}
	res.Recommendations = []model.Recommendation{{Action: "fix what the log names: " + quote + ", then create the Job again"}}
	r := newWorld(t, []runtime.Object{pod("web-1", of("web"), crashing)}).scan(t, &verdicts{byPod: map[string]*api.InvestigationResult{"web-1": res}}, Options{})
	if text := textOf(r); !strings.Contains(text, "    next: fix what the log names: "+quote+", then create the Job again\n    details: ") {
		t.Errorf("text:\n%s", text)
	}
	if text := textOf(r.WithoutLogs()); strings.Contains(text, "jane") || !strings.Contains(text, "next: fix what the log names, then create the Job again") {
		t.Errorf("slack:\n%s", text)
	}
	b, _ := json.Marshal(r)
	if !strings.Contains(string(b), `"next":"fix what the log names`) {
		t.Errorf("json: %s", b)
	}
}

func TestStepWithAWordOfTheLog(t *testing.T) {
	it := Item{}
	top := &model.Hypothesis{Claim: "it cannot find db.internal", ClaimNoLog: "it cannot find a host", Score: &model.ScoreBreakdown{}}
	it.setNext(&api.InvestigationResult{Recommendations: []model.Recommendation{{Action: "check the name db.internal"}}}, top)
	if it.Next != "check the name db.internal" || strings.Contains(it.nextNoLog, "db.internal") {
		t.Errorf("%q, %q", it.Next, it.nextNoLog)
	}
}

// Incident 08: the renewal is late, because the issuer is gone.
func TestCertificateAndItsIssuer(t *testing.T) {
	withKinds(t, [3]string{"cert-manager.io/v1", "clusterissuers", "ClusterIssuer"}, [3]string{"cert-manager.io/v1", "certificaterequests", "CertificateRequest"})
	cert := func(kind, status string, age time.Duration) string {
		return fmt.Sprintf("apiVersion: cert-manager.io/v1\nkind: Certificate\nmetadata: {name: mail-gw, namespace: prod, creationTimestamp: %q}\nspec: {secretName: mail-gw-tls, issuerRef: {kind: %s, name: internal}}\nstatus: {%s}\n", at(age), kind, status)
	}
	issued := func(due time.Duration) string {
		return fmt.Sprintf(`notBefore: %q, notAfter: %q, renewalTime: %q, conditions: [{type: Ready, status: "True"}]`, at(16*time.Minute), at(-44*time.Minute), at(due))
	}
	issuer := func(kind, ready string) string {
		ns := ""
		if kind == "Issuer" {
			ns = ", namespace: prod"
		}
		return fmt.Sprintf("apiVersion: cert-manager.io/v1\nkind: %s\nmetadata: {name: internal%s}\nstatus: {conditions: [{type: Ready, status: %q, message: \"Failed to verify ACME account\"}]}\n", kind, ns, ready)
	}
	request := func(message string, age time.Duration) string {
		return fmt.Sprintf("apiVersion: cert-manager.io/v1\nkind: CertificateRequest\nmetadata: {name: mail-gw-2, namespace: prod, creationTimestamp: %q, annotations: {cert-manager.io/certificate-name: mail-gw}}\nstatus: {conditions: [{type: Ready, status: \"False\", reason: Pending, message: %q}]}\n", at(age), message)
	}
	const never = `conditions: [{type: Ready, status: "False", reason: DoesNotExist, message: "Issuing certificate as Secret does not exist"}]`
	const gone = `Referenced "ClusterIssuer" not found: clusterissuer.cert-manager.io "internal" not found`
	for name, c := range map[string]struct {
		custom []string
		refuse bool
		side   model.Side
		text   string
		next   string
	}{
		"08: the issuer is gone":   {[]string{cert("ClusterIssuer", issued(14*time.Minute), 16*time.Minute), request(gone, 14*time.Minute)}, false, model.SideSetup, "Its issuer clusterissuer/internal does not exist.", "create clusterissuer/internal again"},
		"gone, a minute late":      {[]string{cert("ClusterIssuer", issued(time.Minute), 16*time.Minute)}, false, model.SideSetup, "does not exist", "create clusterissuer/internal again"},
		"no Issuer next to it":     {[]string{cert("Issuer", never, time.Minute)}, false, model.SideWorkload, "Certificate mail-gw was never issued", "create issuer/prod/internal again"},
		"never issued":             {[]string{cert("ClusterIssuer", never, time.Hour)}, false, model.SideUnclear, "was never issued", "name an issuer that exists in Certificate mail-gw"},
		"the issuer does not work": {[]string{cert("ClusterIssuer", issued(14*time.Minute), 16*time.Minute), issuer("ClusterIssuer", "False")}, false, model.SideSetup, "is not ready: Failed to verify ACME account", "repair clusterissuer/internal"},
		"its own does not work":    {[]string{cert("Issuer", issued(14*time.Minute), 16*time.Minute), issuer("Issuer", "False")}, false, model.SideUnclear, "is not ready", "kubectl describe issuers.cert-manager.io internal -n prod"},
		"the issuer is fine":       {[]string{cert("ClusterIssuer", issued(14*time.Minute), 16*time.Minute), issuer("ClusterIssuer", "True"), request("the order is pending", 14*time.Minute)}, false, model.SideUnclear, "The order is pending", "read why cert-manager does not renew"},
		"an old request":           {[]string{cert("ClusterIssuer", issued(14*time.Minute), 16*time.Minute), issuer("ClusterIssuer", "True"), request("something old", 40*time.Minute)}, false, model.SideUnclear, "", "read why cert-manager does not renew"},
		"no right to look":         {[]string{cert("ClusterIssuer", issued(14*time.Minute), 16*time.Minute)}, true, model.SideUnclear, "This account may not read clusterissuer/internal", "read why cert-manager does not renew"},
		"no right, and a request":  {[]string{cert("ClusterIssuer", issued(14*time.Minute), 16*time.Minute), request(gone, 14*time.Minute)}, true, model.SideSetup, "does not exist", "create clusterissuer/internal again"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, []runtime.Object{pod("a")}, c.custom...)
			if c.refuse {
				refuse(w.dyn, func(r, _ string) bool { return r == "clusterissuers" })
			}
			r := w.scan(t, &verdicts{}, Options{Namespace: "prod"})
			if len(r.Risks) != 1 || r.Risks[0].Who.Side != c.side || !strings.Contains(r.Risks[0].Next, c.next) || !strings.Contains(strings.ToLower(r.Risks[0].Text+". "+r.Risks[0].Detail), strings.ToLower(c.text)) {
				t.Fatalf("%+v %+v", r.Risks, r.TooEarly)
			}
			if name == "an old request" && strings.Contains(r.Risks[0].Detail, "something old") {
				t.Error("an old request explains nothing")
			}
			if got := slices.Contains(r.Unchecked, "clusterissuers"); got != c.refuse {
				t.Errorf("not checked: %v", r.Unchecked)
			}
		})
	}
}

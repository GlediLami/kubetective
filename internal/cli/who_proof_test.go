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
	"k8s.io/apimachinery/pkg/util/intstr"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

// A wrong owner is worse than none, so the owner of the workload is named only
// when a fact says so. Every test here is a fact that did not.
func notWorkload(t *testing.T, res *api.InvestigationResult) {
	t.Helper()
	if res.Who == nil || res.Who.Side == model.SideWorkload {
		t.Errorf("who = %+v\ncause: %s", res.Who, topHypothesis(res).Claim)
	}
}

// The Argo CD repo-server is down, slow or full: every app is "the owner has to
// fix the manifests".
func TestUpdateThatTheToolCannotBuild(t *testing.T) {
	for name, msg := range map[string]string{
		"down":      `Failed to load target state: failed to generate manifest for source 1 of 1: rpc error: code = Unavailable desc = connection error: desc = "transport: Error while dialing: dial tcp 10.96.12.7:8081: connect: connection refused"`,
		"slow":      `Failed to load target state: failed to generate manifest for source 1 of 1: rpc error: code = DeadlineExceeded desc = context deadline exceeded`,
		"dns":       `Failed to load target state: failed to generate manifest for source 1 of 1: rpc error: code = Unknown desc = failed to list refs: dial tcp: lookup github.com on 10.96.0.10:53: i/o timeout`,
		"disk full": `Failed to load target state: failed to generate manifest for source 1 of 1: rpc error: code = Internal desc = Failed to fetch default: write /tmp/x: no space left on device`,
	} {
		t.Run(name, func(t *testing.T) {
			app := customObj("argoproj.io/v1alpha1", "Application", "argocd", "shop", map[string]any{
				"spec":   map[string]any{"destination": map[string]any{"server": "https://kubernetes.default.svc", "namespace": "prod"}},
				"status": map[string]any{"sync": map[string]any{"status": "Unknown"}, "conditions": []any{condAgo("ComparisonError", "", "", msg, 2*time.Hour)}}})
			notWorkload(t, investigateUpdate(t, model.ResourceRef{Kind: "application", Namespace: "argocd", Name: "shop"}, app))
		})
	}
	t.Run("flux disk full", func(t *testing.T) {
		u := ks("apps", "", condAgo("Ready", "False", "BuildFailed", "failed to create tmp dir: mkdir /tmp/kustomization-1: no space left on device", 3*time.Hour))
		notWorkload(t, investigateUpdate(t, model.ResourceRef{Kind: "kustomization", Namespace: "flux-system", Name: "apps"}, u))
	})
}

// A log line about the clock, the disk, DNS or a timeout that outsideRE does not
// know blames the workload.
func TestLogThatDoesNotNameTheProcess(t *testing.T) {
	for _, l := range []string{
		"error: token used before issued", "Error: x509 certificate is not yet valid",
		"Error: EROFS: read-only file system, open '/data/x'", "Error: EIO: i/o error, write", "fatal: ENOSPC", "error: write /data/x: disk quota exceeded",
		"java.net.UnknownHostException: db", "ERROR: Name does not resolve", "fatal: Temporary failure resolving 'db'", "error: lookup db on 10.96.0.10:53: read udp: timeout",
		"java.net.SocketTimeoutException: Read timed out", "redis.exceptions.TimeoutError: Timeout connecting to server", "org.postgresql.util.PSQLException: The connection attempt failed.",
		"failed to renew lease kube-system/x: timed out waiting for the condition", "error: 429 Too Many Requests",
	} {
		t.Run(l, func(t *testing.T) {
			if w := answer(t, crashed(l)...); w.Side == model.SideWorkload {
				t.Errorf("%s: %s", w.Side, w.Reason)
			}
		})
	}
}

// The other side: these lines name the program, its settings or its files.
func TestLogThatNamesTheProcess(t *testing.T) {
	for _, l := range []string{
		"panic: runtime error: invalid memory address or nil pointer dereference", "panic: SIGNING_KEY is not set", "DATABASE_URL is required", "FATAL: queue name is not set", "Error: missing required environment variable PORT",
		"ModuleNotFoundError: No module named 'flask'", "Error: Cannot find module '/app/server.js'", "KeyError: 'API_KEY'", "SyntaxError: invalid syntax",
		"Exception in thread \"main\" java.lang.NullPointerException", "java.lang.OutOfMemoryError: Java heap space", "Error: Could not find or load main class com.example.App",
		"Assertion `x != NULL' failed.", "AssertionError: expected 3 workers", "nginx: [emerg] unknown directive \"servr\" in /etc/nginx/nginx.conf:3", "error: unknown flag: --prot",
		"error parsing config file: yaml: line 4: mapping values are not allowed in this context", "sh: 1: gunicorn: not found", "error while loading shared libraries: libssl.so.1.1",
	} {
		t.Run(l, func(t *testing.T) { wantWho(t, answer(t, crashed(l)...), model.SideWorkload, "its log says") })
	}
	// A line of its own does not count when another one names something outside.
	wantWho(t, answer(t, crashed("connecting to db:5432: i/o timeout", "TypeError: Cannot read properties of undefined (reading 'rows')")...), model.SideUnclear, "outside of the process")
	wantWho(t, answer(t, crashed("TypeError: fetch failed")...), model.SideUnclear, "outside of the process")
	wantWho(t, answer(t, crashed("error: 7")...), model.SideUnclear, "does not say if")
}

func TestLogOfAJobThatRanTooLong(t *testing.T) {
	job := model.ResourceRef{Kind: "job", Namespace: "prod", Name: "train"}
	res, err := newEngine(record.NewReplayCollector([]model.Observation{factOn(job, "job.state", payload{"failed": 1, "reason": "DeadlineExceeded", "failed_condition": true, "message": "Job was active longer than specified deadline"})})).
		Investigate(context.Background(), &api.InvestigationRequest{Target: job})
	if err != nil || topHypothesis(res) == nil {
		t.Fatal(res, err)
	}
	notWorkload(t, res)
}

func timesOut(name string) (workload, runtime.Object) {
	w := notReady(name, nil)
	w.spec.Containers[0].ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromInt32(8080)}}}
	return w, event(name+"-abc12-x1", "Unhealthy", `Readiness probe failed: Get "http://10.0.0.1:8080/healthz": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`, 20)
}

// Probes time out, and the facts point at the node.
func TestProbeTimeoutOnABadNode(t *testing.T) {
	t.Run("the node says NetworkUnavailable", func(t *testing.T) {
		n := node(corev1.ConditionTrue)
		n.Status.Conditions = append(n.Status.Conditions, corev1.NodeCondition{Type: corev1.NodeNetworkUnavailable, Status: corev1.ConditionTrue, Reason: "CiliumIsNotUp", LastTransitionTime: ago(20 * time.Minute)})
		w, ev := timesOut("api")
		notWorkload(t, diagnose(t, cluster([]runtime.Object{n, ev}, w), "deployment", "api"))
	})
	t.Run("five workloads of one node time out together", func(t *testing.T) {
		extra, ws := []runtime.Object{node(corev1.ConditionTrue)}, []workload{}
		for _, n := range []string{"api", "web", "pay", "cart", "auth"} {
			w, ev := timesOut(n)
			ws, extra = append(ws, w), append(extra, ev)
		}
		c := cluster(extra, ws...)
		res, err := scan.Run(context.Background(), c, newEngine(k8scollect.New(c)), scan.Options{Now: testNow})
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range res.Items {
			if it.Who.Side == model.SideWorkload || !strings.Contains(it.Who.Reason, "5 workloads on node node-a ") {
				t.Errorf("%s: %s: %s", it.Target, it.Who.Side, it.Who.Reason)
			}
		}
		if len(res.Items) != 5 || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "look at node node-a first: deployment/prod/api") {
			t.Errorf("%d items, notes: %q", len(res.Items), res.Notes)
		}
	})
	t.Run("one workload, and nothing else", func(t *testing.T) {
		w, ev := timesOut("api")
		res := diagnose(t, cluster([]runtime.Object{node(corev1.ConditionTrue), ev}, w), "deployment", "api")
		wantWho(t, res.Who, model.SideUnclear, "no answer in time")
		if a := advice(t, res); !strings.Contains(a, "kubetective investigate node/node-a") {
			t.Errorf("next = %s", a)
		}
	})
	t.Run("the messages that say more", func(t *testing.T) {
		for msg, side := range map[string]model.Side{"HTTP probe failed with statuscode: 404": model.SideWorkload, "HTTP probe failed with statuscode: 503": model.SideUnclear,
			"dial tcp 10.0.0.1:8080: connect: connection refused": model.SideWorkload, "command timed out": model.SideUnclear, "pg_isready: no response": model.SideUnclear} {
			unhealthy := fact("event.recorded", payload{"reason": "Unhealthy", "type": "Warning", "count": 9, "message": "Readiness probe failed: " + msg})
			wantWho(t, answer(t, unhealthy), side, "")
			wantWho(t, answer(t, unhealthy, nodeSays("NetworkUnavailable", "True")), model.SideUnclear, "node-a reports NetworkUnavailable")
		}
	})
}

// The cluster autoscaler is at its limit. The claim says so, the answer does not.
func TestAutoscalerAtItsLimit(t *testing.T) {
	p := pendingPod(func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Gi")}
	})
	notWorkload(t, diagnose(t, cluster([]runtime.Object{worker("n1", nil), p, event("train-1", "FailedScheduling", "0/1 nodes are available: 1 Insufficient memory.", 4),
		event("train-1", "NotTriggerScaleUp", "pod didn't trigger scale-up: 1 max node group size reached", 9)}), "pod", "train-1"))
	large := payload{"resources": []any{payload{"name": "memory", "request": "64Gi", "largest": "16Gi", "offered_by": 3, "too_large": true}}, "candidates": 0, "open": 0}
	facts := pending(large, "0/3 nodes are available: 3 Insufficient memory.")
	for _, reason := range []string{"NotTriggerScaleUp", "FailedToScaleUp", "TriggeredScaleUp"} {
		wantWho(t, answer(t, append(facts[:3:3], fact("event.recorded", payload{"reason": reason, "message": "x"}))...), model.SideUnclear, "An autoscaler looks after the nodes")
	}
}

// The same pod is "unclear" by itself, and "owner of service db" for whoever calls it.
func TestUpstreamGetsTheSameAnswerFromBothSides(t *testing.T) {
	db := healthy("db")
	db.age, db.status.Phase = 10*time.Minute, corev1.PodPending
	db.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", State: waiting("RunContainerError", "failed to create containerd task: no space left on device")}
	ok := node(corev1.ConditionTrue)
	if self := diagnose(t, cluster([]runtime.Object{ok}, db), "deployment", "db"); self.Who.Side != model.SideUnclear {
		t.Fatalf("db itself: %+v", self.Who)
	}
	web := notReady("web", []string{"nc", "-z", "db", "8080"}, dbEnv("db"))
	notWorkload(t, diagnose(t, cluster([]runtime.Object{ok}, db, web), "deployment", "web"))

	// The state alone says no more to the caller than to the owner.
	notWorkload(t, diagnose(t, cluster([]runtime.Object{ok}, crashing("db"), web), "deployment", "web"))

	// A message that names the image does, for both.
	db.status.ContainerStatuses[0].State = waiting("RunContainerError", `failed to create containerd task: exec: "serve": executable file not found in $PATH`)
	wantWho(t, diagnose(t, cluster([]runtime.Object{ok}, db), "deployment", "db").Who, model.SideWorkload, `The command "serve" does not exist`)
	res := diagnose(t, cluster([]runtime.Object{ok}, db, web), "deployment", "web")
	wantWho(t, res.Who, model.SideWorkload, `The command "serve" does not exist`)
	if res.Who.Resource != "service/prod/db" {
		t.Errorf("resource = %q", res.Who.Resource)
	}
}

// NEXT tells people to tolerate a broken node.
func TestNoTolerationForABrokenNode(t *testing.T) {
	for _, taint := range []string{"node.kubernetes.io/unreachable", "node.kubernetes.io/not-ready", "node.kubernetes.io/disk-pressure"} {
		n := worker("n1", func(n *corev1.Node) {
			n.Spec.Taints = []corev1.Taint{{Key: taint, Effect: corev1.TaintEffectNoSchedule}}
		})
		res := diagnose(t, cluster([]runtime.Object{n, pendingPod(func(*corev1.Pod) {}), event("train-1", "FailedScheduling", "0/1 nodes are available: 1 node(s) had untolerated taint {"+taint+": }.", 4)}), "pod", "train-1")
		if a := advice(t, res); strings.Contains(a, "add a toleration") || !strings.Contains(a, "kubectl describe nodes") {
			t.Errorf("who = %s, next = %s", res.Who.Side, a)
		}
	}
}

// A Role cannot grant a right in the whole cluster.
func TestRoleForTheWholeCluster(t *testing.T) {
	res, err := newEngine(record.NewReplayCollector(crashed(`error: nodes is forbidden: User "system:serviceaccount:prod:api" cannot list resource "nodes" in API group "" at the cluster scope`))).
		Investigate(context.Background(), &api.InvestigationRequest{Target: apiPod})
	if err != nil {
		t.Fatal(err)
	}
	if a := advice(t, res); !strings.Contains(a, "a ClusterRole and a ClusterRoleBinding") {
		t.Errorf("next = %s", a)
	}
}

// kubectl refuses rollout status for the strategy OnDelete.
func TestCheckForOnDelete(t *testing.T) {
	yes, w := true, crashing("db")
	ss := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", UID: "s1", CreationTimestamp: ago(time.Hour)},
		Spec: appsv1.StatefulSetSpec{UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType}}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "prod", CreationTimestamp: ago(time.Hour),
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "db", UID: "s1", Controller: &yes}}}, Spec: w.spec, Status: w.status}
	if res := diagnose(t, cluster([]runtime.Object{ss, pod}), "statefulset", "db"); strings.Contains(res.Check, "rollout status") {
		t.Errorf("check = %s", res.Check)
	}
}

// The commands leave out the context, so they ask another cluster.
func TestCommandsForAnotherContext(t *testing.T) {
	_, _, kubeconfig := twoClusters(t) // the current context is prod
	check := func(want string, args ...string) {
		t.Helper()
		out, stderr, _ := run(t, args...)
		n := 0
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, "replay") || strings.Contains(l, "kubetective report") || !strings.Contains(l, "kubectl ") && !strings.Contains(l, "kubetective ") {
				continue
			}
			n++
			if want == "" && strings.Contains(l, "--context") || !strings.Contains(l, want) {
				t.Errorf("%q: want %q in %q", args, want, l)
			}
		}
		if n == 0 {
			t.Errorf("%q: no command in %s%s", args, out, stderr)
		}
	}
	check("kubectl --context staging rollout status deployment/checkout -n prod", "investigate", brokenPod, "--context", "staging")
	check("--context staging", "investigate", brokenPod, "--context", "staging", "--details")
	check("", "investigate", brokenPod)
	check("", "investigate", brokenPod, "--context", "prod")
	check("", "investigate", brokenPod, "--kubeconfig", kubeconfig)
	staging, err := chooseCluster("", "staging")
	if got := staging.inCommands("    kubetective investigate deployment/a -n prod"); err != nil || got != "    kubetective investigate --context staging deployment/a -n prod" {
		t.Errorf("a line of a scan: %q, %v", got, err)
	}
	// What leaves the machine names the cluster instead.
	out, _, _ := run(t, "investigate", brokenPod, "--context", "staging", "--format", "markdown")
	if strings.Contains(out, "--context") || !strings.Contains(out, "\nCluster: staging\n") {
		t.Errorf("markdown:\n%s", out)
	}

	t.Setenv("KUBECONFIG", "")
	check("kubectl --kubeconfig "+shellQuote(kubeconfig)+" --context staging rollout", "investigate", brokenPod, "--context", "staging", "--kubeconfig", kubeconfig)
}

// A record does not hold the context. It names the cluster when somebody named it.
func TestReplayNamesTheCluster(t *testing.T) {
	twoClusters(t)
	replayed := func() string {
		id, _ := recordIncident(t, "--context", "staging")
		out, _, _ := run(t, "replay", id)
		if strings.Contains(out, "--context") {
			t.Errorf("a context out of nowhere:\n%s", out)
		}
		return out
	}
	if out := replayed(); strings.Contains(out, "CLUSTER: ") {
		t.Errorf("a hash is no name:\n%s", out)
	}
	t.Setenv("KUBETECTIVE_CLUSTER_ID", "shop-staging")
	if out := replayed(); !strings.Contains(out, "\nCLUSTER: shop-staging. The commands above use the current context") {
		t.Errorf("no name:\n%s", out)
	}
}

// The kind without its group: with Cluster API or Rancher next to CloudNativePG,
// kubectl takes the other Cluster.
func TestDescribeNamesTheGroup(t *testing.T) {
	u := ks("apps", "", condAgo("Ready", "False", "HealthCheckFailed", "health check failed after 5m0s: timeout waiting for: [Cluster/prod/db status: 'InProgress']", 3*time.Hour))
	res := investigateUpdate(t, model.ResourceRef{Kind: "kustomization", Namespace: "flux-system", Name: "apps"}, u)
	if a := advice(t, res); strings.Contains(a, "kubectl describe cluster db") {
		t.Errorf("next = %s", a)
	}
	if a := advice(t, res); !strings.Contains(a, "look at cluster/prod/db first") || !strings.Contains(a, "kubectl api-resources") {
		t.Errorf("no group, and next = %s", a)
	}
	// Flux keeps the group in the list of what it applied, and Argo CD writes it down.
	u = ks("apps", "prod_db_postgresql.cnpg.io_Cluster", condAgo("Ready", "False", "HealthCheckFailed", "health check failed after 5m0s: timeout waiting for: [Cluster/prod/db status: 'InProgress']", 3*time.Hour))
	res = investigateUpdate(t, model.ResourceRef{Kind: "kustomization", Namespace: "flux-system", Name: "apps"}, u)
	if a := advice(t, res); !strings.Contains(a, "kubectl describe cluster.postgresql.cnpg.io db -n prod") {
		t.Errorf("next = %s", a)
	}
}

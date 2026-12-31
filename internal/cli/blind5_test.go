package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The fifth blind test, by version 1.8.0. The names here are others than in the test.

const calling = `Internal error occurred: failed calling webhook "check.policy.example.com": failed to call webhook: Post "https://hook.policy.svc:443/validate?timeout=10s": `

// refusedAt is the message of a FailedCreate event of the ReplicaSet, some time ago.
func refusedAt(name, msg string, d time.Duration) *corev1.Event {
	e := eventOn("ReplicaSet", "api-6d5f7c9b8", "FailedCreate", `Error creating: `+msg)
	e.Name, e.LastTimestamp = name, ago(d)
	return e
}

// hookThatRuns is a webhook with ready pods, and a Deployment that failed first with msg.
func hookThatRuns(msg string, since time.Duration, events ...runtime.Object) []runtime.Object {
	dep := blockedDeployment(msg)
	dep.Status.Conditions[0].LastUpdateTime = ago(since)
	dep.Status.Conditions[0].LastTransitionTime = ago(since)
	yes := true
	objs := []runtime.Object{dep, policyHook("check.policy.example.com"),
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "api-6d5f7c9b8", Namespace: "prod", UID: "rs-api", CreationTimestamp: ago(10 * time.Minute),
			OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: "api", UID: "d-api", Controller: &yes}}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "hook-0", Namespace: "policy", Labels: map[string]string{"app": "hook"}, CreationTimestamp: ago(time.Hour)},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
				ContainerStatuses: []corev1.ContainerStatus{{Name: "hook", Ready: true, State: running(true, time.Hour)}}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: "policy"}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "hook"}}},
		&corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "hook", Namespace: "policy"}, Subsets: []corev1.EndpointSubset{{Addresses: []corev1.EndpointAddress{{IP: "10.0.0.9"}}}}}}
	return append(objs, events...)
}

func TestNewestAnswerOfAWebhookWins(t *testing.T) {
	const refusal = calling + "dial tcp 10.96.30.95:443: connect: connection refused"
	const unknown = calling + "tls: failed to verify certificate: x509: certificate signed by unknown authority"
	const guard = "validatingwebhookconfiguration/policy-guard"
	for name, c := range map[string]struct {
		first  string
		events []runtime.Object
		claim  string
		step   []string
		not    string
	}{
		"a certificate of another CA": {refusal, []runtime.Object{refusedAt("a", refusal, 9*time.Minute), refusedAt("b", unknown, time.Minute)},
			"does not trust the certificate of its Service policy/hook, because the caBundle in " + guard + " does not fit it", []string{"caBundle", guard}, "refused the connection"},
		"expired": {refusal, []runtime.Object{refusedAt("b", calling+"tls: failed to verify certificate: x509: certificate has expired or is not yet valid: current time 2026-10-01T12:00:00Z is after 2026-09-01T00:00:00Z", time.Minute)},
			"the certificate of its Service policy/hook expired", []string{"renew the certificate", guard}, "refused the connection"},
		"not valid yet": {refusal, []runtime.Object{refusedAt("b", calling+"x509: certificate has expired or is not yet valid: current time 2026-10-01T12:00:00Z is before 2026-11-01T00:00:00Z", time.Minute)},
			"the certificate of its Service policy/hook is not valid yet", []string{"certificate", guard}, "expired"},
		"another host name": {refusal, []runtime.Object{refusedAt("b", calling+"tls: failed to verify certificate: x509: certificate is valid for hook, hook.other.svc, not hook.policy.svc", time.Minute)},
			"the certificate of its Service policy/hook is not made for the name hook.policy.svc", []string{"hook.policy.svc", "certificate"}, "refused the connection"},
		"refused then and now": {refusal, []runtime.Object{refusedAt("a", refusal, time.Minute)},
			"its Service policy/hook refused the connection", []string{"repair service/policy/hook first"}, "certificate"},
		"an old certificate error": {unknown, []runtime.Object{refusedAt("a", unknown, 9*time.Minute), refusedAt("b", refusal, time.Minute)},
			"its Service policy/hook refused the connection", []string{"repair service/policy/hook first"}, "certificate"},
		"it answers now and says no": {refusal, []runtime.Object{refusedAt("b", `admission webhook "check.policy.example.com" denied the request: no latest tag`, time.Minute)},
			"the admission webhook check.policy.example.com denied the pod", []string{"change what the admission webhook"}, "does not answer"},
		"an event from before the condition": {unknown, []runtime.Object{refusedAt("a", refusal, 30*time.Minute)},
			"does not trust the certificate", []string{"caBundle"}, "refused the connection"},
		"another webhook": {refusal, []runtime.Object{refusedAt("b", strings.Replace(unknown, "check.policy", "other.policy", 1), time.Minute)},
			"check.policy.example.com does not answer: its Service policy/hook refused the connection", []string{"repair service/policy/hook first"}, "certificate"},
		"no TLS at all": {refusal, []runtime.Object{refusedAt("b", calling+"tls: first record does not look like a TLS handshake", time.Minute)},
			"the TLS connection to its Service policy/hook fails", []string{"repair service/policy/hook first"}, "does not trust"},
	} {
		t.Run(name, func(t *testing.T) {
			since := 9 * time.Minute
			res := diagnose(t, fake.NewSimpleClientset(hookThatRuns(c.first, since, c.events...)...), "deployment", "api")
			wantTop(t, res, model.CatCreateBlocked, c.claim)
			wantWho(t, res.Who, model.SideSetup, "")
			if top := topHypothesis(res); strings.Contains(top.Claim, c.not) {
				t.Errorf("claim = %s", top.Claim)
			}
			for _, s := range c.step {
				if a := advice(t, res); !strings.Contains(a, s) {
					t.Errorf("no %q in: %s", s, a)
				}
			}
		})
	}
}

const (
	readyRefused = `Readiness probe failed: Get "http://10.0.0.1:8080/": dial tcp 10.0.0.1:8080: connect: connection refused`
	liveTimeout  = `Liveness probe failed: Get "http://10.0.0.1:8080/deep": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`
	liveKill     = "Container app failed liveness probe, will be restarted"
)

// killedByProbe crashes in a loop, because the kubelet kills it. Each event is newer than
// the one before.
func killedByProbe(name, kill string, change func(*corev1.Container), msgs ...string) []runtime.Object {
	w := crashing(name)
	w.status.ContainerStatuses[0].LastTerminationState.Terminated.ExitCode = 137
	get := func(path string, timeout int32) *corev1.Probe {
		return &corev1.Probe{TimeoutSeconds: timeout, PeriodSeconds: 5, FailureThreshold: 2,
			ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: path, Port: intstr.FromInt32(8080)}}}
	}
	c := &w.spec.Containers[0]
	c.LivenessProbe, c.ReadinessProbe = get("/deep", 0), get("/", 7)
	if change != nil {
		change(c)
	}
	objs := adds(w, func(*corev1.Pod) {})
	k := event(name+"-abc12-x1", "Killing", kill, 6)
	objs = append(objs, k)
	for i, m := range msgs {
		e := event(name+"-abc12-x1", "Unhealthy", m, 4)
		e.Name, e.LastTimestamp = fmt.Sprintf("%s.%d", name, i), ago(time.Duration(5*(len(msgs)-i))*time.Second)
		objs = append(objs, e)
	}
	return objs
}

func TestTheProbeThatKillsIsQuoted(t *testing.T) {
	logs := map[string]string{"prod/app": "stock listening on 8080"}
	for name, msgs := range map[string][]string{"readiness last": {liveTimeout, readyRefused}, "readiness first": {readyRefused, liveTimeout}} {
		t.Run(name, func(t *testing.T) {
			res := said(t, killedByProbe("stock", liveKill, nil, msgs...), logs, "deployment", "stock")
			wantTop(t, res, model.CatProbe, "The kubelet keeps killing the container because its probe fails: Liveness probe failed")
			if top := topHypothesis(res); strings.Contains(top.Claim, "Readiness") || !strings.Contains(top.Claim, "The probe allows 1 s for an answer") {
				t.Errorf("claim = %s", top.Claim)
			}
			for _, e := range res.Evidence {
				if strings.Contains(e.Claim, "Readiness") {
					t.Errorf("evidence %s", e.Claim)
				}
			}
			wantNext(t, res, "liveness probe", "1 s", "timeoutSeconds", "deployment/stock", "path")
			notNext(t, res, "readiness", "fix the port")
			wantWho(t, res.Who, model.SideUnclear, "no answer in time")
		})
	}

	t.Run("startup", func(t *testing.T) {
		objs := killedByProbe("stock", "Container app failed startup probe, will be restarted", func(c *corev1.Container) {
			c.StartupProbe = c.LivenessProbe.DeepCopy()
			c.StartupProbe.TimeoutSeconds = 3
		}, strings.Replace(liveTimeout, "Liveness", "Startup", 1), readyRefused)
		res := said(t, objs, logs, "deployment", "stock")
		wantTop(t, res, model.CatProbe, "The probe allows 3 s for an answer")
		wantNext(t, res, "startup probe", "3 s")
	})

	t.Run("only the readiness event is left", func(t *testing.T) {
		res := said(t, killedByProbe("stock", liveKill, nil, readyRefused), logs, "deployment", "stock")
		wantTop(t, res, model.CatProbe, "because its liveness probe fails. The message of that probe was not seen")
		if top := topHypothesis(res); strings.Contains(top.Claim, "Readiness") || strings.Contains(top.Claim, "refused") {
			t.Errorf("claim = %s", top.Claim)
		}
		wantNext(t, res, "liveness probe", "kubectl")
		notNext(t, res, "readiness", "fix the port")
		wantWho(t, res.Who, model.SideUnclear, "")
	})

	t.Run("a liveness probe that is refused", func(t *testing.T) {
		res := said(t, killedByProbe("stock", liveKill, nil, strings.Replace(readyRefused, "Readiness", "Liveness", 1)), logs, "deployment", "stock")
		if top := topHypothesis(res); strings.Contains(top.Claim, "allows 1 s for an answer") {
			t.Errorf("claim = %s", top.Claim)
		}
		notNext(t, res, "timeoutSeconds")
	})

	t.Run("a startup probe that passed since", func(t *testing.T) {
		res := said(t, killedByProbe("stock", liveKill, nil, strings.Replace(readyRefused, "Readiness", "Startup", 1), liveTimeout), logs, "deployment", "stock")
		wantTop(t, res, model.CatProbe, "Liveness probe failed")
		if strings.Contains(topHypothesis(res).Claim, "Nothing answers") {
			t.Errorf("claim = %s", topHypothesis(res).Claim)
		}
	})

	t.Run("no kill", func(t *testing.T) {
		w := notReady("stock", nil)
		res := said(t, append(adds(w, func(*corev1.Pod) {}), event("stock-abc12-x1", "Unhealthy", readyRefused, 9)), logs, "deployment", "stock")
		wantTop(t, res, model.CatProbe, "Probe failing: Readiness probe failed")
		wantNext(t, res, "fix the port of the readiness probe")
	})
}

func TestTimeoutAfterTheProbeChanged(t *testing.T) {
	old := func(s *corev1.PodSpec) { s.Containers[0].LivenessProbe.HTTPGet.Path = "/" }
	res := said(t, released(killedByProbe("stock", liveKill, nil, liveTimeout, readyRefused), old), nil, "deployment", "stock")
	wantTop(t, res, model.CatProbe, "It came with the last rollout, which changed probes of app")
	wantWho(t, res.Who, model.SideWorkload, "changed nothing but its probes")

	// With another change next to it, nobody knows which one makes it slow.
	both := func(s *corev1.PodSpec) { old(s); s.Containers[0].Image = "stock:0" }
	res = said(t, released(killedByProbe("stock", liveKill, nil, liveTimeout), both), nil, "deployment", "stock")
	wantWho(t, res.Who, model.SideUnclear, "no answer in time")

	// Only the readiness probe changed, and the liveness probe kills.
	other := func(s *corev1.PodSpec) { s.Containers[0].ReadinessProbe.HTTPGet.Path = "/old" }
	res = said(t, released(killedByProbe("stock", liveKill, nil, liveTimeout), other), nil, "deployment", "stock")
	wantWho(t, res.Who, model.SideUnclear, "no answer in time")
}

// onHostNetwork is a workload that calls the Service metrics-store, which is healthy.
func onHostNetwork(w workload, change func(*corev1.PodSpec), more ...runtime.Object) []runtime.Object {
	w.spec.HostNetwork, w.spec.DNSPolicy = true, corev1.DNSClusterFirst
	if change != nil {
		change(&w.spec)
	}
	return append(append(adds(w, func(*corev1.Pod) {}), healthy("metrics-store").objects()...), more...)
}

func TestHostNetworkWithoutItsDNSPolicy(t *testing.T) {
	const loop = "wget: bad address 'metrics-store'\ncollector: push failed, 0 samples delivered\n"
	logs := func(s string) map[string]string { return map[string]string{"prod/app": s} }
	unhealthy := event("collector-abc12-x1", "Unhealthy", "Readiness probe failed: ", 9)
	const claim = "uses the network of its node (hostNetwork). With dnsPolicy ClusterFirst it then asks the DNS of the node, which does not know service prod/metrics-store"
	right := func(t *testing.T, res *api.InvestigationResult) {
		t.Helper()
		wantTop(t, res, model.CatDNS, claim)
		wantNext(t, res, "set dnsPolicy to ClusterFirstWithHostNet in deployment/collector")
		wantWho(t, res.Who, model.SideWorkload, "dnsPolicy")
	}
	t.Run("not ready, and the log goes on after the lookup", func(t *testing.T) {
		right(t, said(t, onHostNetwork(notReady("collector", nil), nil, unhealthy), logs(strings.Repeat(loop, 4)), "deployment", "collector"))
	})
	t.Run("in a crash loop", func(t *testing.T) {
		right(t, said(t, onHostNetwork(crashing("collector"), nil), logs("starting\ndial tcp: lookup metrics-store.prod.svc.cluster.local: no such host\n"), "deployment", "collector"))
	})
	t.Run("the probe command says it", func(t *testing.T) {
		w := notReady("collector", []string{"wget", "http://metrics-store:8080/"})
		right(t, said(t, onHostNetwork(w, nil, event("collector-abc12-x1", "Unhealthy", "Readiness probe failed: wget: bad address 'metrics-store'", 9)), nil, "deployment", "collector"))
	})
	t.Run("dnsPolicy left out", func(t *testing.T) {
		right(t, said(t, onHostNetwork(notReady("collector", nil), func(s *corev1.PodSpec) { s.DNSPolicy = "" }, unhealthy), logs(strings.Repeat(loop, 4)), "deployment", "collector"))
	})

	for name, c := range map[string]struct {
		change func(*corev1.PodSpec)
		log    string
		probe  string
	}{
		"a name outside of the cluster": {nil, strings.ReplaceAll(strings.Repeat(loop, 4), "metrics-store", "push.partner.example.com"), ""},
		"no Service of that name":       {nil, strings.ReplaceAll(strings.Repeat(loop, 4), "metrics-store", "metrics-stroe"), ""},
		"no failed lookup":              {nil, "collector started\npushing to metrics-store\n", ""},
		"the Service refuses":           {nil, strings.Repeat("dial tcp 10.0.0.8:80: connect: connection refused\n", 4), ""},
		"it only waits for the port":    {nil, "waiting for metrics-store:8080\n", ""},
		"the right policy":              {func(s *corev1.PodSpec) { s.DNSPolicy = corev1.DNSClusterFirstWithHostNet }, strings.Repeat(loop, 4), ""},
		"policy Default":                {func(s *corev1.PodSpec) { s.HostNetwork, s.DNSPolicy = false, corev1.DNSDefault }, strings.Repeat(loop, 4), ""},
		"no hostNetwork":                {func(s *corev1.PodSpec) { s.HostNetwork = false }, strings.Repeat(loop, 4), ""},
		"its own name server":           {func(s *corev1.PodSpec) { s.DNSConfig = &corev1.PodDNSConfig{Nameservers: []string{"10.96.0.10"}} }, strings.Repeat(loop, 4), ""},
		"another error at the end":      {nil, strings.Repeat(loop, 4) + "fatal: config key interval is invalid\n", ""},
		// The kubelet asks an HTTP probe from the node, whatever the pod has set.
		"an HTTP probe": {func(s *corev1.PodSpec) {
			s.Containers[0].ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Host: "metrics-store", Port: intstr.FromInt32(80)}}}
		}, "", `Readiness probe failed: Get "http://metrics-store/": dial tcp: lookup metrics-store: no such host`},
	} {
		t.Run(name, func(t *testing.T) {
			ev := unhealthy
			if c.probe != "" {
				ev = event("collector-abc12-x1", "Unhealthy", c.probe, 9)
			}
			res := said(t, onHostNetwork(notReady("collector", nil), c.change, ev), logs(c.log), "deployment", "collector")
			for _, h := range res.Hypotheses {
				if strings.Contains(h.Claim, "hostNetwork") {
					t.Errorf("claim = %s", h.Claim)
				}
			}
			notNext(t, res, "ClusterFirstWithHostNet")
		})
	}
}

// What a failed call leads to is no other error. That holds for every pod.
func TestTheLineAfterAFailedCall(t *testing.T) {
	unhealthy := event("collector-abc12-x1", "Unhealthy", "Readiness probe failed: ", 9)
	run := func(log string) *api.InvestigationResult {
		return said(t, append(adds(notReady("collector", nil), func(*corev1.Pod) {}), unhealthy), map[string]string{"prod/app": log}, "deployment", "collector")
	}
	wantTop(t, run(strings.Repeat("dial tcp 10.9.0.7:5432: connect: connection refused\npush failed, 3 samples lost\n", 3)), model.CatUpstream, "10.9.0.7:5432")
	for _, log := range []string{
		"dial tcp 10.9.0.7:5432: connect: connection refused\ndisk quota is invalid\n",
		strings.Repeat("dial tcp 10.9.0.7:5432: connect: connection refused\nretry in 5 s\n", 2) + strings.Repeat("schema version 7 is invalid\n", 2),
		// A service that is only nice to have fails first, and the real reason comes after it, each time.
		strings.Repeat("WARN lookup statsd.prod.svc.cluster.local: no such host\nERROR config key interval is invalid\n", 4),
		strings.Repeat("WARN lookup statsd.prod.svc.cluster.local: no such host\nERROR migration failed: no column id\n", 4),
	} {
		if top := topHypothesis(run(log)); top != nil && top.Category == model.CatUpstream {
			t.Errorf("%q: %s", log, top.Claim)
		}
	}
}

const (
	volumeElsewhere = "0/3 nodes are available: 1 node(s) didn't match PersistentVolume's node affinity, 2 node(s) didn't match Pod's node affinity/selector. preemption: 0/3 nodes are available: 3 Preemption is not helpful for scheduling."
	noRoomNoVolume  = "0/3 nodes are available: 1 Insufficient cpu, 2 node(s) didn't match Pod's node affinity/selector."
)

// boundTo is a claim whose volume exists on the nodes with one of the values of the label.
func boundTo(claim, label string, values ...string) []runtime.Object {
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-" + claim}}
	if label != "" {
		pv.Spec.NodeAffinity = &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{
			{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: label, Operator: corev1.NodeSelectorOpIn, Values: values}}}}}}
	}
	return []runtime.Object{pv, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: claim, Namespace: "prod", CreationTimestamp: ago(48 * time.Hour)},
		Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-" + claim}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}}
}

// gallery has no node. It uses the claim pictures and asks for the pool fast. Node a and
// b are in the pool general, and c is in the pool fast.
func gallery(msg string, change func(*corev1.PodSpec)) []runtime.Object {
	w := healthy("gallery")
	w.age = 5 * time.Minute
	w.spec.NodeSelector = map[string]string{"pool": "fast"}
	w.spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "pictures"}}}}
	if change != nil {
		change(&w.spec)
	}
	w.status = corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: msg}}}
	objs := adds(w, func(p *corev1.Pod) { p.Spec.NodeName, p.Status.StartTime = "", nil })
	for name, pool := range map[string]string{"a": "general", "b": "general", "c": "fast"} {
		objs = append(objs, worker(name, func(n *corev1.Node) { n.Labels["pool"] = pool }))
	}
	return append(objs, event("gallery-abc12-x1", "FailedScheduling", msg, 3))
}

func TestVolumeOnOtherNodesThanThePodAsksFor(t *testing.T) {
	const host = "kubernetes.io/hostname"
	run := func(t *testing.T, objs ...runtime.Object) *api.InvestigationResult {
		return said(t, objs, nil, "deployment", "gallery")
	}
	const claim = "claim pictures lives on node a, and the pod asks for a node with pool=fast, so no node fits both"
	res := run(t, append(gallery(volumeElsewhere, nil), boundTo("pictures", host, "a")...)...)
	wantTop(t, res, model.CatScheduling, claim)
	wantNext(t, res, "node selector of deployment/gallery", "node a", "move the data of claim pictures")
	notNext(t, res, "--show-labels", "add a node")
	wantWho(t, res.Who, model.SideUnclear, "volume")

	t.Run("the words of older clusters, and a zone", func(t *testing.T) {
		old := strings.Replace(volumeElsewhere, "didn't match PersistentVolume's node affinity", "had volume node affinity conflict", 1)
		res := run(t, append(gallery(old, nil), boundTo("pictures", "pool", "general")...)...)
		wantTop(t, res, model.CatScheduling, "claim pictures lives on nodes a, b, and the pod asks for a node with pool=fast")
	})
	t.Run("an affinity", func(t *testing.T) {
		res := run(t, append(gallery(volumeElsewhere, func(s *corev1.PodSpec) {
			s.NodeSelector = nil
			s.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{
				{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "pool", Operator: corev1.NodeSelectorOpNotIn, Values: []string{"general"}}}}}}}}
		}), boundTo("pictures", host, "a")...)...)
		wantTop(t, res, model.CatScheduling, "claim pictures lives on node a, and the pod asks for a node with pool NotIn general")
	})
	t.Run("the last rollout changed the selector", func(t *testing.T) {
		objs := released(append(gallery(volumeElsewhere, nil), boundTo("pictures", host, "a")...), func(s *corev1.PodSpec) { s.NodeSelector = map[string]string{"pool": "general"} })
		res := run(t, objs...)
		wantTop(t, res, model.CatScheduling, claim)
		wantWho(t, res.Who, model.SideWorkload, "last rollout")
	})

	for name, objs := range map[string][]runtime.Object{
		"the volume is on the node that it asks for":       append(gallery(noRoomNoVolume, nil), boundTo("pictures", host, "c")...),
		"one of the places of the volume fits":             append(gallery(volumeElsewhere, nil), boundTo("pictures", host, "a", "c")...),
		"a volume that can go anywhere":                    append(gallery(noRoomNoVolume, nil), boundTo("pictures", "")...),
		"the pod asks for no node":                         append(gallery(volumeElsewhere, func(s *corev1.PodSpec) { s.NodeSelector = nil }), boundTo("pictures", host, "a")...),
		"no node has the label":                            append(gallery(volumeElsewhere, func(s *corev1.PodSpec) { s.NodeSelector["pool"] = "none" }), boundTo("pictures", host, "a")...),
		"the node of the volume is gone":                   append(gallery(volumeElsewhere, nil), boundTo("pictures", host, "gone")...),
		"the scheduler says nothing about it (no message)": append(gallery(noRoomNoVolume, nil), boundTo("pictures", host, "a")...),
	} {
		t.Run(name, func(t *testing.T) {
			res := run(t, objs...)
			if top := topHypothesis(res); top == nil || strings.Contains(top.Claim, "so no node fits both") {
				t.Errorf("top = %+v", top)
			}
		})
	}
}

func TestVolumeThatMayNotBeRead(t *testing.T) {
	for _, kind := range []string{"persistentvolumes", "nodes"} {
		c := fake.NewSimpleClientset(append(gallery(volumeElsewhere, nil), boundTo("pictures", "kubernetes.io/hostname", "a")...)...)
		refuse(c, func(verb, resource, _ string) bool { return resource == kind })
		res := diagnoseWith(t, c, extensions{}, "deployment", "gallery")
		wantTop(t, res, model.CatScheduling, "Pod cannot be scheduled: 0/3 nodes are available: 1 node(s) didn't match PersistentVolume's node affinity")
		if b, _ := json.Marshal(res.EvidenceGaps); !strings.Contains(string(b), kind) {
			t.Errorf("no gap for %s: %s", kind, b)
		}
	}
	// Nobody needs the volumes when the scheduler does not speak of them, and get is no
	// right that KubeTective asks for.
	c := fake.NewSimpleClientset(append(gallery(noRoomNoVolume, nil), boundTo("pictures", "kubernetes.io/hostname", "a")...)...)
	refuse(c, func(_, resource, _ string) bool { return resource == "persistentvolumes" })
	if b, _ := json.Marshal(diagnoseWith(t, c, extensions{}, "deployment", "gallery").EvidenceGaps); strings.Contains(string(b), "persistentvolumes") {
		t.Errorf("gaps = %s", b)
	}
	c = fake.NewSimpleClientset(append(gallery(volumeElsewhere, nil), boundTo("pictures", "kubernetes.io/hostname", "a")...)...)
	refuse(c, func(verb, resource, _ string) bool { return resource == "persistentvolumes" && verb != "list" })
	wantTop(t, diagnoseWith(t, c, extensions{}, "deployment", "gallery"), model.CatScheduling, "so no node fits both")
}

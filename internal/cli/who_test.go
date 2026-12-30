package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/collect"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

var apiPod = model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "api-1"}

type payload = map[string]any

func fact(kind string, p payload) model.Observation { return factOn(apiPod, kind, p) }

func factOn(on model.ResourceRef, kind string, p payload) model.Observation {
	return collect.NewObservation(kind, model.SourceRef{System: "k8s"}, testNow.Add(-time.Minute), on, p, 1)
}

// answer runs the shipped engine over facts, as a replay does.
func answer(t *testing.T, facts ...model.Observation) *model.Who {
	t.Helper()
	res, err := newEngine(record.NewReplayCollector(facts)).Investigate(context.Background(), &api.InvestigationRequest{Target: apiPod})
	if err != nil {
		t.Fatal(err)
	}
	return res.Who
}

func wantWho(t *testing.T, w *model.Who, side model.Side, reason string) {
	t.Helper()
	if w == nil {
		t.Fatalf("no answer, want %s", side)
	}
	if w.Side != side || !strings.Contains(w.Reason, reason) {
		t.Errorf("who = %s: %s\nwant %s with %q", w.Side, w.Reason, side, reason)
	}
}

func noPull(msg string) model.Observation {
	return fact("container.waiting", payload{"container": "app", "reason": "ImagePullBackOff", "message": "Back-off pulling image \"r.example/api:v9\": " + msg})
}

func pending(p payload, msg string) []model.Observation {
	base := payload{"nodes": 3, "matching": 3, "candidates": 3, "open": 3, "cordoned": 0}
	for k, v := range p {
		base[k] = v
	}
	return []model.Observation{fact("pod.state", payload{"phase": "Pending"}), fact("scheduling.nodes", base),
		fact("event.recorded", payload{"reason": "FailedScheduling", "type": "Warning", "message": msg})}
}

func crashed(lines ...any) []model.Observation {
	out := []model.Observation{fact("container.waiting", payload{"container": "app", "reason": "CrashLoopBackOff", "restarts": 5, "last_exit_code": 1}),
		fact("container.terminated", payload{"container": "app", "reason": "Error", "exit_code": 1, "restarts": 5})}
	if len(lines) > 0 {
		out = append(out, fact("log.snippet", payload{"container": "app", "lines": lines, "line_count": len(lines)}))
	}
	return out
}

func committed(changes []any) model.Observation {
	o := fact("git.commit", payload{"sha": "9f2c1a7d", "message": "api: tidy up", "changes": changes})
	o.Timestamp = o.Timestamp.Add(-5 * time.Minute)
	return o
}

func killedForMemory(limit string) []model.Observation {
	out := []model.Observation{fact("container.terminated", payload{"container": "app", "reason": "OOMKilled", "exit_code": 137, "restarts": 4})}
	if limit != "" {
		out = append(out, fact("container.spec", payload{"container": "app", "limits": payload{"memory": limit}}))
	}
	return out
}

func noRight(resource string) model.Observation {
	return fact("read.failed", payload{"resource": resource, "in_namespace": "prod", "lost": "something", "refused": true})
}

var nodeA = model.ResourceRef{Kind: "node", Name: "node-a"}

func nodeSays(typ, status string) model.Observation {
	return factOn(nodeA, "node.condition", payload{"type": typ, "status": status, "reason": "x"})
}

// The same symptom has different owners. Each pair here is one of them and the
// look-alike that must not be blamed on the same people.
func TestWhoSplitsACategory(t *testing.T) {
	large := payload{"resources": []any{payload{"name": "memory", "request": "64Gi", "largest": "16Gi", "offered_by": 3, "too_large": true}}, "candidates": 0, "open": 0}
	for name, tc := range map[string]struct {
		facts  []model.Observation
		side   model.Side
		reason string
	}{
		"image does not exist":         {[]model.Observation{noPull("manifest unknown")}, model.SideWorkload, "does not have the image"},
		"pull secret":                  {[]model.Observation{noPull("401 Unauthorized"), fact("pod.state", payload{"phase": "Pending", "pull_secrets": []any{"regcred"}})}, model.SideWorkload, "pull secret regcred"},
		"the node logs in itself":      {[]model.Observation{noPull("403 Forbidden"), fact("pod.state", payload{"phase": "Pending", "pull_secrets": []any{}})}, model.SideUnclear, "login of the node"},
		"a record without that fact":   {[]model.Observation{noPull("401 Unauthorized")}, model.SideUnclear, "not recorded"},
		"a commit, and only time":      {append(crashed(), committed(nil)), model.SideUnclear, "no proof"},
		"a commit, and its own error":  {append(crashed("panic: SIGNING_KEY is not set"), committed(nil)), model.SideWorkload, "SIGNING_KEY"},
		"a commit, and a connection":   {append(crashed("error: dial tcp 10.0.0.5:5432: connect: connection refused"), committed(nil)), model.SideUnclear, "no proof"},
		"registry does not answer":     {[]model.Observation{noPull("dial tcp 1.2.3.4:443: i/o timeout")}, model.SideUnclear, "registry did not give a normal answer"},
		"registry name not resolved":   {[]model.Observation{noPull("dial tcp: lookup r.example: no such host, not found")}, model.SideUnclear, "registry"},
		"pull fails without a reason":  {[]model.Observation{fact("container.waiting", payload{"container": "app", "reason": "ImagePullBackOff", "message": "Back-off pulling image"})}, model.SideUnclear, "not recorded"},
		"request larger than any node": {pending(large, "0/3 nodes are available: 3 Insufficient memory."), model.SideWorkload, "largest node has 16Gi"},
		"nodes are full":               {pending(nil, "0/3 nodes are available: 3 Insufficient memory."), model.SideUnclear, "no room"},
		"nodes are cordoned":           {pending(payload{"candidates": 1, "open": 0, "cordoned": 1, "cordoned_nodes": []any{"node-a"}}, "0/3 nodes are available: 1 node(s) were unschedulable."), model.SidePlatform, "cordoned"},
		"taint of somebody":            {pending(payload{"candidates": 1, "open": 0, "untolerated": []any{payload{"taint": "team=ml:NoSchedule", "nodes": 1}}}, "0/3 nodes are available: 1 node(s) had untolerated taint(s)."), model.SideUnclear, "taint team=ml"},
		"taint of a broken node":       {pending(payload{"candidates": 1, "open": 0, "untolerated": []any{payload{"taint": "node.kubernetes.io/unreachable:NoSchedule", "nodes": 1}}}, "0/3 nodes are available: 1 node(s) had untolerated taint(s)."), model.SidePlatform, "problem"},
		"over its own memory limit":    {killedForMemory("512Mi"), model.SideWorkload, "memory limit of 512Mi"},
		"killed for memory, no limit":  {killedForMemory(""), model.SideUnclear, "no memory limit"},
		"evicted, the node was full": {[]model.Observation{fact("pod.state", payload{"phase": "Failed", "reason": "Evicted", "message": "The node was low on resource: memory. Threshold quantity: 100Mi"})},
			model.SideUnclear, "node runs out"},
		"evicted for its own volume": {[]model.Observation{fact("pod.state", payload{"phase": "Failed", "reason": "Evicted", "message": "Usage of EmptyDir volume \"scratch\" exceeds the limit \"16Mi\"."})},
			model.SideWorkload, "storage limit"},
		"its log names its own error":  {crashed("panic: SIGNING_KEY is not set"), model.SideWorkload, "SIGNING_KEY is not set"},
		"its log names a connection":   {crashed("error: dial tcp 10.0.0.5:5432: connect: connection refused", "fatal: startup failed"), model.SideUnclear, "outside of the process"},
		"it crashes without a log":     {crashed(), model.SideUnclear, "no log line"},
		"its last line is no error":    {crashed("warming cache"), model.SideUnclear, "no log line"},
		"DNS down":                     {append(crashed("lookup db: no such host"), factOn(model.ResourceRef{Kind: "deployment", Namespace: "kube-system", Name: "coredns"}, "deployment.state", payload{"replicas": 2, "desired_replicas": 2, "ready_replicas": 0, "available_replicas": 0, "context": true}), fact("event.recorded", payload{"reason": "Failed", "type": "Warning", "message": "lookup db: no such host"})), model.SidePlatform, "cluster DNS"},
		"DNS up, a name is not found":  {append(crashed("lookup db: no such host"), factOn(model.ResourceRef{Kind: "deployment", Namespace: "kube-system", Name: "coredns"}, "deployment.state", payload{"replicas": 2, "desired_replicas": 2, "ready_replicas": 2, "available_replicas": 2, "context": true})), model.SideUnclear, ""},
		"the node is under pressure":   {append(killedForMemory("512Mi"), nodeSays("MemoryPressure", "True")), model.SideUnclear, "different owners"},
		"RBAC refuses the application": {crashed(`Error: pods is forbidden: User "system:serviceaccount:prod:api" cannot list resource "pods" in API group "" in the namespace "prod"`), model.SideSetup, "RBAC"},
	} {
		t.Run(name, func(t *testing.T) { wantWho(t, answer(t, tc.facts...), tc.side, tc.reason) })
	}
}

// A refused read that can change the answer takes it back. One that cannot does
// not, but it is still listed.
func TestWhoWithRefusedReads(t *testing.T) {
	probe := fact("event.recorded", payload{"reason": "Unhealthy", "type": "Warning", "count": 9, "message": "Readiness probe failed: HTTP probe failed with statuscode: 500"})
	wantWho(t, answer(t, probe), model.SideWorkload, "own probe")
	wantWho(t, answer(t, probe, noRight("services")), model.SideUnclear, "could not read services")

	w := answer(t, append(killedForMemory("512Mi"), noRight("nodes"))...)
	wantWho(t, w, model.SideWorkload, "512Mi")
	if strings.Contains(w.Reason, "node") || strings.Join(w.NotVisible, ", ") != "nodes, control plane" {
		t.Errorf("nodes were not read: %q, not visible %q", w.Reason, w.NotVisible)
	}
	w = answer(t, append(killedForMemory("512Mi"), nodeSays("Ready", "True"), nodeSays("MemoryPressure", "False"))...)
	if !strings.HasSuffix(w.Reason, "The node looks healthy.") || strings.Join(w.NotVisible, ", ") != "control plane" {
		t.Errorf("the node was read: %q, not visible %q", w.Reason, w.NotVisible)
	}
}

func TestWhoWithoutAVerdict(t *testing.T) {
	if w := diagnose(t, cluster(nil, healthy("api")), "deployment", "api").Who; w != nil {
		t.Errorf("nothing is wrong, and somebody has to act: %+v", w)
	}
	wantWho(t, answer(t, fact("container.running", payload{"container": "app", "ready": false, "started_seconds": 4000}), fact("pod.state", payload{"phase": "Running", "ready": false, "age_seconds": 4000})), model.SideUnclear, "no rule explains it")
	res := look(t, fake.NewSimpleClientset(), "deployment", "nope")
	wantWho(t, res.Who, model.SideUnclear, "not found or could not be read")
}

func dbEnv(host string) corev1.EnvVar { return corev1.EnvVar{Name: "DB_HOST", Value: host} }

// The owner of the upstream has to act, and not the one of the target.
func TestWhoNamesTheOwnerOfTheUpstream(t *testing.T) {
	waits := []string{"sh", "-c", "nc -z db 5432"}
	gone := func(message string, secrets ...string) workload {
		w := brokenImage("db")
		w.status.ContainerStatuses[0].State = waiting("ImagePullBackOff", "Back-off pulling image: "+message)
		for _, s := range secrets {
			w.spec.ImagePullSecrets = append(w.spec.ImagePullSecrets, corev1.LocalObjectReference{Name: s})
		}
		return w
	}
	c := cluster(nil, notReady("api", waits, dbEnv("db")), gone("manifest unknown"), healthy("cache"))
	label(t, c, "db", map[string]string{"team": "storage"})
	label(t, c, "api", map[string]string{"team": "shop"})
	w := diagnose(t, c, "deployment", "api").Who
	wantWho(t, w, model.SideWorkload, "service db is down")
	if w.Resource != "service/prod/db" || w.Label() != "owner of service/prod/db" {
		t.Errorf("resource = %q, label = %q", w.Resource, w.Label())
	}
	if got := w.OwnerText(); got != "team storage (service/prod/db)" {
		t.Errorf("owner = %q, want the one of the upstream and never the one of the target", got)
	}
	// The registry can be the one that is down. The service is still named, and the
	// owner of the target is not.
	for message, tc := range map[string]struct {
		secrets []string
		side    model.Side
		reason  string
	}{
		"401 Unauthorized":            {nil, model.SideUnclear, "login of the node"},
		"403 Forbidden":               {[]string{"regcred"}, model.SideWorkload, "pull secret regcred"},
		"dial tcp: i/o timeout":       {nil, model.SideUnclear, "registry did not give a normal answer"},
		"the kubelet gives no reason": {nil, model.SideUnclear, "reason was not recorded"},
	} {
		c := cluster(nil, notReady("api", waits, dbEnv("db")), gone(message, tc.secrets...))
		label(t, c, "db", map[string]string{"team": "storage"})
		label(t, c, "api", map[string]string{"team": "shop"})
		res := diagnose(t, c, "deployment", "api")
		wantWho(t, res.Who, tc.side, tc.reason)
		if got := res.Who.OwnerText(); got != "team storage (service/prod/db)" {
			t.Errorf("%s: owner = %q", message, got)
		}
		if got := res.Recommendations[0].Action + " " + res.Check; !strings.Contains(got, "look at service/prod/db first") || !strings.Contains(got, "service-name=db") {
			t.Errorf("%s: next = %q", message, got)
		}
	}
	// A pod that waits for a node is not a mistake of its owner.
	db := brokenImage("db")
	db.status = corev1.PodStatus{Phase: corev1.PodPending}
	wantWho(t, diagnose(t, cluster(nil, notReady("api", waits, dbEnv("db")), db), "deployment", "api").Who, model.SideUnclear, "Pending")
}

// label sets labels on the Deployment and the Service of a workload.
func label(t *testing.T, c *fake.Clientset, name string, set map[string]string) {
	t.Helper()
	ctx := context.Background()
	d, err := c.AppsV1().Deployments("prod").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.Labels = set
	s, err := c.CoreV1().Services("prod").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s.Labels = set
	if _, err = c.AppsV1().Deployments("prod").Update(ctx, d, metav1.UpdateOptions{}); err == nil {
		_, err = c.CoreV1().Services("prod").Update(ctx, s, metav1.UpdateOptions{})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func inNamespace(set map[string]string) []runtime.Object {
	return []runtime.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "prod", Annotations: set}}}
}

func TestOwnerInformation(t *testing.T) {
	long := strings.Repeat("x", 300)
	for name, tc := range map[string]struct {
		workload, namespace map[string]string
		keys                []string
		want                string
	}{
		"nothing":                 {nil, nil, nil, ""},
		"managed-by is no owner":  {map[string]string{"app.kubernetes.io/managed-by": "Helm"}, nil, nil, ""},
		"label of the workload":   {map[string]string{"example.com/team": "shop"}, map[string]string{"owner": "somebody"}, nil, "example.com/team shop (deployment/prod/api)"},
		"namespace as a fallback": {nil, map[string]string{"contact": "shop@example.com"}, nil, "contact shop@example.com (namespace/prod)"},
		"own key":                 {map[string]string{"team": "shop", "squad": "blue"}, nil, []string{"squad"}, "squad blue (deployment/prod/api)"},
		"switched off":            {map[string]string{"team": "shop"}, map[string]string{"team": "shop"}, []string{"none"}, ""},
		"long and with a newline": {nil, map[string]string{"owner": "a\n\x1b[31mb " + long}, nil, "owner a [31mb " + long[:71] + "… (namespace/prod)"},
	} {
		t.Run(name, func(t *testing.T) {
			c := cluster(inNamespace(tc.namespace), brokenImage("api"))
			label(t, c, "api", tc.workload)
			res, err := newEngine(k8scollect.New(c).WithOwnerKeys(tc.keys)).Investigate(context.Background(), &api.InvestigationRequest{
				Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}, Window: api.Since(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Who.OwnerText(); got != tc.want {
				t.Errorf("owner = %q\nwant    %q", got, tc.want)
			}
		})
	}
}

// Owner information names people. It never leaves with a shared record, and it
// does not change the verdict.
func TestOwnerInformationIsNotShared(t *testing.T) {
	c := cluster(inNamespace(map[string]string{"owner": "jane.doe"}), brokenImage("api"))
	res := diagnose(t, c, "deployment", "api")
	if res.Who.OwnerText() == "" {
		t.Fatal("no owner in the result, so this test proves nothing")
	}
	inc := record.BuildIncident("v", &api.InvestigationRequest{Target: res.Incident.Target}, res, "c")
	clean, _ := redact.New(redact.Options{KeepMessages: true, KeepImages: true}).Incident(inc)
	for _, o := range clean.Observations {
		if o.Kind == "resource.contact" || strings.Contains(strings.ToLower(mustJSON(t, o)), "jane") {
			t.Errorf("the shared record names the owner: %+v", o)
		}
	}
	replay, err := newEngine(record.NewReplayCollector(clean.Observations)).Investigate(context.Background(), &api.InvestigationRequest{Target: apiPod})
	if err != nil {
		t.Fatal(err)
	}
	if replay.Who.Side != res.Who.Side || len(replay.Who.Owner) != 0 {
		t.Errorf("replay says %+v, the original %+v", replay.Who, res.Who)
	}
}

func TestOwnerInformationRefused(t *testing.T) {
	c := cluster(nil, brokenImage("api"))
	refuse(c, kinds("namespaces"))
	res := look(t, c, "deployment", "api")
	found := false
	for _, g := range res.EvidenceGaps {
		found = found || strings.Contains(g.Description, "whether the namespace names an owner")
	}
	if !found {
		t.Errorf("the refused read is not visible: %+v", res.EvidenceGaps)
	}
}

func TestOwnerOfADaemonSet(t *testing.T) {
	ds := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "prod", UID: "u", CreationTimestamp: ago(time.Hour), Annotations: map[string]string{"example.com/owner": "observability"}}}
	pod := brokenImage("agent").objects()[2].(*corev1.Pod)
	pod.OwnerReferences = []metav1.OwnerReference{{Kind: "DaemonSet", Name: "agent", UID: "u"}}
	w := diagnose(t, answerLogs(fake.NewSimpleClientset(ds, pod)), "pod", pod.Name).Who
	if got := w.OwnerText(); got != "example.com/owner observability (daemonset/prod/agent)" {
		t.Errorf("owner = %q", got)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every place that shows a verdict shows who has to act. The owner leaves the
// machine only when the user named the keys.
func TestWhoIsShown(t *testing.T) {
	const team, address = "@channel <!here> payments", "jane@example.com"
	for name, keys := range map[string][]string{"default keys": nil, "keys of the user": {"team"}} {
		t.Run(name, func(t *testing.T) {
			c := cluster(inNamespace(map[string]string{"team": team + " " + address}), brokenImage("api"))
			pods, _ := c.CoreV1().Pods("prod").List(context.Background(), metav1.ListOptions{})
			pods.Items[0].Status.ContainerStatuses[0].State = waiting("ImagePullBackOff", "Back-off pulling image: manifest unknown")
			_, _ = c.CoreV1().Pods("prod").Update(context.Background(), &pods.Items[0], metav1.UpdateOptions{})
			e := newEngine(k8scollect.New(c).WithOwnerKeys(keys))
			res, err := e.Investigate(context.Background(), &api.InvestigationRequest{Target: model.ResourceRef{Kind: "deployment", Namespace: "prod", Name: "api"}, Window: api.Since(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			ranked, err := scan.Run(context.Background(), c, e, scan.Options{})
			if err != nil {
				t.Fatal(err)
			}
			var short, long, md, scanned, posted, table bytes.Buffer
			for _, err := range []error{renderShort(&short, res, nil), renderText(&long, res, nil), report.Markdown(&md, res)} {
				if err != nil {
					t.Fatal(err)
				}
			}
			ranked.Text(&scanned)
			ranked.Shared().Text(&posted)
			ranked.Markdown(&table, report.Escape)

			for name, tc := range map[string]struct{ text, want string }{
				"short":         {short.String(), "\nOWNER: team @channel"},
				"details":       {long.String(), "\nWHO ACTS\n  workload owner. The registry answers, and it does not have the image.\n  owner: team @channel"},
				"JSON":          {mustJSON(t, res), `"owner":[{"key":"team"`},
				"markdown":      {md.String(), "**WHO ACTS: workload owner.** The registry answers"},
				"chat":          {report.Plain(res), "\nWho acts: workload owner. The registry answers"},
				"scan":          {scanned.String(), "\n    who acts: workload owner, team @channel"},
				"scan in Slack": {posted.String(), "\n    who acts: workload owner"},
				"scan, a table": {table.String(), "| Who acts |"},
			} {
				if !strings.Contains(tc.text, tc.want) {
					t.Errorf("%s has no %q:\n%s", name, tc.want, tc.text)
				}
			}
			for name, text := range map[string]string{"markdown": md.String(), "chat": report.Plain(res), "scan in Slack": posted.String()} {
				if strings.Contains(text, "payments") != (keys != nil) {
					t.Errorf("%s: owner shown = %v:\n%s", name, keys == nil, text)
				}
			}
			for name, text := range map[string]string{"markdown": md.String(), "chat": report.Plain(res), "table": table.String()} {
				if strings.Contains(text, address) {
					t.Errorf("%s holds an address:\n%s", name, text)
				}
			}
			if strings.Contains(md.String(), "@channel") || strings.Contains(md.String(), "<!here>") {
				t.Errorf("the owner text is not escaped:\n%s", md.String())
			}
			// The choice is in the record, so a replay keeps it.
			again, err := newEngine(record.NewReplayCollector(res.Observations)).Investigate(context.Background(), &api.InvestigationRequest{Target: res.Incident.Target})
			if err != nil {
				t.Fatal(err)
			}
			if got := again.Who.Shared().OwnerText() != ""; got != (keys != nil) {
				t.Errorf("replay shares the owner: %v", got)
			}
		})
	}
}

package scan

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

func on(node string) func(*corev1.Pod) { return func(p *corev1.Pod) { p.Spec.NodeName = node } }

func claims(name string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "d", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: name}}}}
	}
}

func node(name, zone, pool string, ready bool) *corev1.Node {
	status := corev1.ConditionTrue
	if !ready {
		status = corev1.ConditionUnknown
	}
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"topology.kubernetes.io/zone": zone, "eks.amazonaws.com/nodegroup": pool}},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status, LastTransitionTime: ago(time.Hour)}}}}
}

// fleet has nine nodes in three zones. Zone a has the pools big and small, and
// every node runs four healthy pods.
func fleet() []runtime.Object {
	var out []runtime.Object
	for i := range 9 {
		name, zone := fmt.Sprintf("node-%d", i), string("abc"[i/3])
		out = append(out, node(name, "eu-"+zone, []string{"big", "small", "small"}[i%3], true))
		for j := range 4 {
			out = append(out, pod(fmt.Sprintf("ok-%d-%d", i, j), of(fmt.Sprintf("ok-%d-%d", i, j)), on(name)))
		}
	}
	return out
}

func groupsOf(r *Result) string {
	var out []string
	for _, g := range r.Groups {
		s := g.ID + " " + g.Basis
		if c := g.Counts; c != nil {
			s += fmt.Sprintf(" %d/%d %d/%d", c.Broken, c.BrokenTotal, c.Healthy, c.HealthyTotal)
		}
		out = append(out, s+" "+strings.ReplaceAll(strings.Join(g.Workloads, ","), "deployment/prod/", ""))
	}
	return strings.Join(out, "; ")
}

func TestGroupsByWhereThePodsRun(t *testing.T) {
	missing := func(name string) *api.InvestigationResult {
		return verdict(model.SevHigh, 0.9, model.CatMissingConfig, "Missing ConfigMap "+name)
	}
	bad := func(nodes ...string) (out []runtime.Object) {
		for i, n := range nodes {
			out = append(out, pod(fmt.Sprintf("bad-%d", i), of(fmt.Sprintf("bad-%d", i)), on(n), crashing))
		}
		return out
	}
	for name, c := range map[string]struct {
		pods []runtime.Object
		by   map[string]*api.InvestigationResult
		want string
	}{
		"one node":                   {bad("node-7", "node-7", "node-7", "node-7"), nil, "node/node-7 comparison 4/4 4/36 bad-0,bad-1,bad-2,bad-3"},
		"one node and one elsewhere": {bad("node-7", "node-7", "node-7", "node-7", "node-1"), nil, "node/node-7 comparison 4/5 4/36 bad-0,bad-1,bad-2,bad-3"},
		"everywhere":                 {bad("node-0", "node-1", "node-3", "node-5", "node-7", "node-8"), nil, ""},
		"two are not many":           {bad("node-7", "node-7"), nil, ""},
		"one zone":                   {bad("node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0", "node-1", "node-2", "node-0"), nil, "zone/eu-a comparison 19/19 12/36 " + "bad-0,bad-1,bad-10,bad-11,bad-12,bad-13,bad-14,bad-15,bad-16,bad-17,bad-18,bad-2,bad-3,bad-4,bad-5,bad-6,bad-7,bad-8,bad-9"},
		"their own reasons":          {bad("node-7", "node-7", "node-7", "node-7"), map[string]*api.InvestigationResult{"bad-0": missing("a"), "bad-1": missing("b"), "bad-2": missing("c")}, ""},
		"one has its own":            {bad("node-7", "node-7", "node-7", "node-7", "node-7"), map[string]*api.InvestigationResult{"bad-0": missing("a")}, "node/node-7 comparison 4/5 4/36 bad-1,bad-2,bad-3,bad-4"},
		// Its pods fail on other nodes too, so the node is not why.
		"one fails elsewhere too": {append(bad("node-7", "node-7", "node-7", "node-7"), pod("wide-1", of("wide"), on("node-7"), crashing), pod("wide-2", of("wide"), on("node-2"), crashing)), nil,
			"node/node-7 comparison 4/6 4/36 bad-0,bad-1,bad-2,bad-3"},
		"one Deployment is one fact": {[]runtime.Object{pod("x-1", of("x"), on("node-7"), crashing), pod("x-2", of("x"), on("node-7"), crashing), pod("x-3", of("x"), on("node-7"), crashing), pod("x-4", of("x"), on("node-7"), crashing)}, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			res := newWorld(t, append(fleet(), c.pods...)).scan(t, &verdicts{byPod: c.by}, Options{Max: 50})
			if got := groupsOf(res); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

// Most healthy pods are on the node too, so it says nothing.
func TestATraitOfEverybodyIsNoGroup(t *testing.T) {
	objs := []runtime.Object{node("only", "z", "p", true)}
	for i := range 40 {
		objs = append(objs, pod(fmt.Sprintf("ok-%d", i), of(fmt.Sprintf("ok-%d", i)), on("only")))
	}
	for i := range 6 {
		objs = append(objs, pod(fmt.Sprintf("bad-%d", i), of(fmt.Sprintf("bad-%d", i)), on("only"), crashing))
	}
	if got := groupsOf(newWorld(t, objs).scan(t, &verdicts{}, Options{})); got != "" {
		t.Errorf("got %s", got)
	}
	// Without any healthy pod there is nothing to compare with.
	if got := groupsOf(newWorld(t, append(objs[:1:1], objs[41:]...)).scan(t, &verdicts{}, Options{})); got != "" {
		t.Errorf("only broken ones: %s", got)
	}
}

func nodeDown(name string) *api.InvestigationResult {
	r := verdict(model.SevCritical, 0.95, model.CatNodeDown, "Node "+name+" is not ready")
	r.Hypotheses[0].ID = "nodenotready." + name
	r.Who = &model.Who{Side: model.SidePlatform, Reason: "x"}
	return r
}

func TestNodesThatAreDown(t *testing.T) {
	down := func(names ...string) []runtime.Object {
		objs := fleet()
		for _, o := range objs {
			if n, ok := o.(*corev1.Node); ok {
				for _, name := range names {
					if n.Name == name {
						n.Status.Conditions[0].Status = corev1.ConditionUnknown
					}
				}
			}
		}
		return objs
	}
	by := map[string]*api.InvestigationResult{}
	objs := down("node-7")
	for i := range 2 {
		n := fmt.Sprintf("bad-%d", i)
		objs = append(objs, pod(n, of(n), on("node-7"), crashing))
		by[n] = nodeDown("node-7")
	}
	res := newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{})
	if got := groupsOf(res); got != "node/node-7 verdict 2/2 4/36 bad-0,bad-1" || res.Groups[0].Who.Side != model.SidePlatform {
		t.Errorf("one node: %s", got)
	}
	if text := textOf(res); !strings.Contains(text, "A. 2 of 2 broken pods run on node node-7, and 4 of 36 healthy ones\n     the node is not ready since 2026-10-01 11:00 UTC") || !strings.Contains(text, "belongs to: A") {
		t.Errorf("text = %s", text)
	}

	// Three nodes at once are a zone and not three nodes.
	objs, by = down("node-0", "node-1", "node-2"), map[string]*api.InvestigationResult{}
	for i := range 15 {
		n, at := fmt.Sprintf("bad-%d", i), fmt.Sprintf("node-%d", i%3)
		objs = append(objs, pod(n, of(n), on(at), crashing))
		by[n] = nodeDown(at)
	}
	res = newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{Max: 5})
	if len(res.Groups) != 1 || res.Groups[0].ID != "zone/eu-a" || res.Groups[0].Who.Side != model.SidePlatform || res.Groups[0].NotInvestigated != 10 || res.Groups[0].Facts[0] != "3 of its 3 nodes are not ready" {
		t.Errorf("a zone: %s %+v", groupsOf(res), res.Groups)
	}
}

func TestSamePodsInTwoTraits(t *testing.T) {
	objs := fleet()
	objs = append(objs, node("gpu-1", "eu-z", "gpu", true), node("gpu-2", "eu-z", "gpu", true))
	for i := range 6 {
		n := fmt.Sprintf("bad-%d", i)
		objs = append(objs, pod(n, of(n), on(fmt.Sprintf("gpu-%d", i%2+1)), crashing))
	}
	res := newWorld(t, objs).scan(t, &verdicts{}, Options{})
	if len(res.Groups) != 1 || res.Groups[0].ID != "node-pool/gpu" || strings.Join(res.Groups[0].Also, ",") != "zone eu-z" {
		t.Errorf("%s %+v", groupsOf(res), res.Groups)
	}
}

func TestGroupByStorageClass(t *testing.T) {
	objs := fleet()
	claim := func(name, class string) {
		objs = append(objs, &corev1.PersistentVolumeClaim{ObjectMeta: meta(name, time.Hour), Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &class}})
	}
	for i := range 6 {
		n := fmt.Sprintf("db-%d", i)
		objs = append(objs, pod(n, of(n), on(fmt.Sprintf("node-%d", i)), claims(n), crashing))
		claim(n, "fast")
		n = fmt.Sprintf("files-%d", i)
		objs = append(objs, pod(n, of(n), on(fmt.Sprintf("node-%d", i)), claims(n)))
		claim(n, "slow")
	}
	w := newWorld(t, objs)
	if got := groupsOf(w.scan(t, &verdicts{}, Options{})); got != "storage-class/fast comparison 6/6 0/42 db-0,db-1,db-2,db-3,db-4,db-5" {
		t.Errorf("got %s", got)
	}
	w.client.PrependReactor("list", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, forbidden("persistentvolumeclaims")
	})
	if res := w.scan(t, &verdicts{}, Options{}); len(res.Groups) > 0 || !strings.Contains(strings.Join(res.Unchecked, " "), "persistentvolumeclaims") {
		t.Errorf("refused: %s, unchecked %v", groupsOf(res), res.Unchecked)
	}
}

func pullFails(image, message string) *api.InvestigationResult {
	r := verdict(model.SevHigh, 0.89, model.CatImage, "Image pull failure: "+message)
	r.Incident.Target = model.ResourceRef{Kind: "pod", Namespace: "prod", Name: "x"}
	r.Observations = []model.Observation{
		{Kind: "container.spec", Payload: map[string]any{"container": "app", "image": image}},
		{Kind: "container.waiting", Payload: map[string]any{"container": "app", "reason": "ImagePullBackOff"}},
	}
	return r
}

func missesConfig(ns, name string) *api.InvestigationResult {
	r := verdict(model.SevHigh, 0.9, model.CatMissingConfig, `Missing ConfigMap "`+name+`": the pod references it and cannot start without it`)
	r.Incident.Target = model.ResourceRef{Kind: "pod", Namespace: ns, Name: "x"}
	return r
}

func TestGroupsByWhatTheVerdictsBlame(t *testing.T) {
	webhook := verdict(model.SevHigh, 0.9, model.CatCreateBlocked, "Pods of deployment/prod/a cannot be created: the admission webhook check.example.com does not answer: its Service has no pods")
	quota := func(ns string) *api.InvestigationResult {
		r := verdict(model.SevHigh, 0.9, model.CatCreateBlocked, "Pods of deployment/x/a cannot be created: the quota compute is used up (requested 1, used 2, limit 2)")
		r.Incident.Target = model.ResourceRef{Kind: "deployment", Namespace: ns, Name: "a"}
		return r
	}
	const timeout, gone = "dial tcp: lookup registry.example.com: i/o timeout", "manifest unknown: not found"
	unsure := pullFails("registry.example.com/a:1", timeout)
	unsure.Hypotheses[0].Score.Score = 0.5
	for name, c := range map[string]struct {
		a, b, c *api.InvestigationResult
		want    string
	}{
		"a registry that does not answer": {pullFails("registry.example.com/a:1", timeout), pullFails("registry.example.com/b:1", timeout), nil, "registry/registry.example.com verdict 2/3 1/1 a,b"},
		// Two typos in the same registry are two problems.
		"two missing images":  {pullFails("registry.example.com/a:1", gone), pullFails("registry.example.com/b:1", gone), nil, ""},
		"one missing image":   {pullFails("registry.example.com/a:1", gone), pullFails("registry.example.com/a:1", gone), nil, "image/registry.example.com/a:1 verdict 2/3 0/1 a,b"},
		"not sure":            {unsure, unsure, nil, ""},
		"webhook":             {webhook, webhook, webhook, "admission/check.example.com verdict a,b,c"},
		"quota":               {quota("prod"), quota("prod"), nil, "admission/prod/compute verdict a,b"},
		"quotas of two teams": {quota("prod"), quota("test"), nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			by := map[string]*api.InvestigationResult{"a": c.a, "b": c.b}
			if c.c != nil {
				by["c"] = c.c
			}
			objs := append(fleet(), pod("young", of("young"), func(p *corev1.Pod) {
				p.CreationTimestamp = ago(5 * time.Minute)
				p.Spec.Containers = []corev1.Container{{Name: "x", Image: "registry.example.com/other:1"}}
			}))
			for i, n := range []string{"a", "b", "c"} {
				objs = append(objs, pod(n, of(n), on(fmt.Sprintf("node-%d", i)), crashing))
			}
			if got := groupsOf(newWorld(t, objs).scan(t, &verdicts{byPod: by}, Options{Since: time.Hour})); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestGroupByDeploy(t *testing.T) {
	workload := func(name string) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: meta(name, 24*time.Hour), Status: appsv1.DeploymentStatus{Replicas: 1}}
	}
	app := func(at string) string {
		s := "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata: {name: shop, namespace: argocd}\nspec: {destination: {server: \"https://kubernetes.default.svc\", namespace: prod}}\nstatus:\n" +
			"  history: [{revision: 9f2c1a7d00112233445566778899aabbccddeeff, deployStartedAt: \"" + at + "\", deployedAt: \"" + at + "\"}]\n  resources:\n"
		for i := range 4 {
			s += fmt.Sprintf("  - {group: apps, kind: Deployment, namespace: prod, name: a-%d, status: Synced}\n", i)
		}
		return s
	}
	var objs []runtime.Object
	for i := range 4 {
		n := fmt.Sprintf("a-%d", i)
		objs = append(objs, workload(n), pod(n, of(n), crashing, func(p *corev1.Pod) { p.CreationTimestamp = ago(20 * time.Minute) }))
	}
	for i := range 12 {
		n := fmt.Sprintf("other-%d", i)
		objs = append(objs, workload(n), pod(n, of(n)))
	}
	res := newWorld(t, objs, app("2026-10-01T11:38:00Z")).scan(t, &verdicts{}, Options{})
	if got := groupsOf(res); got != "deploy/application/argocd/shop comparison 4/4 0/12 a-0,a-1,a-2,a-3" || !strings.Contains(textOf(res), "with revision 9f2c1a7d0011, and") {
		t.Errorf("got %s\n%s", got, textOf(res))
	}
	// The object that all of them miss is the stronger answer, and the deploy may have
	// taken it away.
	lost := map[string]*api.InvestigationResult{}
	for i := range 4 {
		lost[fmt.Sprintf("a-%d", i)] = missesConfig("prod", "env")
	}
	res = newWorld(t, objs, app("2026-10-01T11:38:00Z")).scan(t, &verdicts{byPod: lost}, Options{})
	if got := groupsOf(res); got != "configmap/prod/env verdict a-0,a-1,a-2,a-3" || !strings.Contains(textOf(res), "all of them belong to application/argocd/shop, and that was deployed at 2026-10-01 11:38 UTC with revision 9f2c1a7d0011") {
		t.Errorf("got %s\n%s", got, textOf(res))
	}
	if got := groupsOf(newWorld(t, objs, app("2026-10-01T11:55:00Z")).scan(t, &verdicts{}, Options{})); got != "" {
		t.Errorf("the pods are older than the deploy: %s", got)
	}
	if got := groupsOf(newWorld(t, objs, app("2026-10-01T08:00:00Z")).scan(t, &verdicts{}, Options{})); got != "" {
		t.Errorf("the deploy was long before: %s", got)
	}
}

func TestGroupsInJSONAndState(t *testing.T) {
	objs := fleet()
	for i := range 4 {
		n := fmt.Sprintf("bad-%d", i)
		objs = append(objs, pod(n, of(n), on("node-7"), crashing))
	}
	w, st := newWorld(t, objs), &State{Seen: map[string]time.Time{}}
	b, _ := json.Marshal(w.scan(t, &verdicts{}, Options{State: st}))
	for _, want := range []string{`"groups":[{"id":"node/node-7","kind":"node","name":"node-7","basis":"comparison"`, `"counts":{"of":"pods","broken":4,"broken_total":4,"healthy":4,"healthy_total":36}`, `"group":"node/node-7"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("json misses %s:\n%s", want, b)
		}
	}
	if got := groupsOf(w.scan(t, &verdicts{}, Options{State: st})); got != "" {
		t.Errorf("a known group is no news: %s", got)
	}
	b, _ = json.Marshal(newWorld(t, nil).scan(t, &verdicts{}, Options{}))
	if !strings.Contains(string(b), `"groups":[]`) {
		t.Errorf("json = %s", b)
	}
}

func forbidden(resource string) error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: resource}, "", nil)
}

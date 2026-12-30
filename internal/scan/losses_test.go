package scan

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/GlediLami/kubetective/internal/model"
)

// setWith is a StatefulSet that is ready, with the events about its pod db-0.
func setWith(first, last time.Duration, n int32, message string) []runtime.Object {
	one := int32(1)
	ev := func(kind, name, reason, msg string) runtime.Object {
		return &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: name + "." + reason, Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: kind, Namespace: "prod", Name: name},
			Reason: reason, Message: msg, Type: "Warning", Count: n, FirstTimestamp: ago(first), LastTimestamp: ago(last)}
	}
	objs := []runtime.Object{
		&appsv1.StatefulSet{ObjectMeta: meta("db", 24*time.Hour), Spec: appsv1.StatefulSetSpec{Replicas: &one}, Status: appsv1.StatefulSetStatus{Replicas: 1, ReadyReplicas: 1}},
		pod("db-0", owner("StatefulSet", "db"), func(p *corev1.Pod) {
			p.CreationTimestamp = ago(70 * time.Second)
			p.Status.Conditions[0].LastTransitionTime = ago(65 * time.Second)
		}),
		ev("StatefulSet", "db", "RecreatingFailedPod", "StatefulSet prod/db is recreating failed Pod db-0"),
	}
	if message != "" {
		objs = append(objs, ev("Pod", "db-0", "Evicted", message))
	}
	return objs
}

// kubeletOnly takes out the events of the controller. Kubernetes 1.36 on kind had none
// about the failed pod.
func kubeletOnly(objs []runtime.Object) []runtime.Object {
	return slices.DeleteFunc(objs, func(o runtime.Object) bool { e, ok := o.(*corev1.Event); return ok && e.Reason != "Evicted" })
}

// waves are pods of the StatefulSet that a node evicts together, n times in ten minutes.
func waves(n int32, pods ...string) []runtime.Object {
	objs := setWith(2*time.Minute, 2*time.Minute, 1, "")[:2]
	for i, p := range pods {
		for reason, o := range map[string]corev1.ObjectReference{"Evicted": {Kind: "Pod", Namespace: "prod", Name: p}, "RecreatingFailedPod": {Kind: "StatefulSet", Namespace: "prod", Name: "db"}} {
			objs = append(objs, &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: p + reason, Namespace: "prod"}, InvolvedObject: o, Reason: reason,
				Message: "StatefulSet prod/db is recreating failed Pod " + p, Count: n, FirstTimestamp: ago(10 * time.Minute), LastTimestamp: ago(2*time.Minute + time.Duration(i)*time.Second)})
		}
	}
	return objs
}

// folded adds the event that stands for many similar ones.
func folded(objs []runtime.Object, node string) []runtime.Object {
	return append(objs, &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "folded", Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: "DaemonSet", Namespace: "prod", Name: "agent"},
		Reason: "FailedDaemonPod", Message: "(combined from similar events): Found failed daemon pod prod/agent-zzzzz on node " + node + ", will try to kill it", Count: 14, FirstTimestamp: ago(20 * time.Minute), LastTimestamp: ago(time.Minute)})
}

func revisionOf(kind, name string, since time.Duration) runtime.Object {
	yes := true
	return &appsv1.ControllerRevision{ObjectMeta: metav1.ObjectMeta{Name: name + "-1", Namespace: "prod", CreationTimestamp: ago(since), OwnerReferences: []metav1.OwnerReference{{Kind: kind, Name: name, Controller: &yes}}}, Revision: 2}
}

// The controllers of StatefulSets and DaemonSets delete a failed pod before they make
// the next one, so only events stay.
func TestPodsThatTheirControllerDeletes(t *testing.T) {
	const own = `Usage of EmptyDir volume "tmp" exceeds the limit "10Mi". `
	daemon := func(nodes ...string) []runtime.Object {
		objs := []runtime.Object{
			&appsv1.DaemonSet{ObjectMeta: meta("agent", 24*time.Hour), Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 3, CurrentNumberScheduled: 3, NumberReady: 3}},
			pod("agent-abcde", owner("DaemonSet", "agent")),
		}
		for i, n := range nodes {
			objs = append(objs, &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprint("e", i), Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: "DaemonSet", Namespace: "prod", Name: "agent"},
				Reason: "FailedDaemonPod", Message: fmt.Sprintf("Found failed daemon pod prod/agent-%05d on node %s, will try to kill it", i, n), Count: 1, LastTimestamp: ago(time.Duration(i+1) * time.Minute)})
		}
		return objs
	}
	for name, c := range map[string]struct {
		objs []runtime.Object
		want string // empty when it is quiet
	}{
		"only the kubelet says so":      {kubeletOnly(setWith(29*time.Minute, 75*time.Second, 20, own)), "20 pods of statefulset/prod/db failed like this"},
		"only the kubelet, two waves":   {kubeletOnly(waves(2, "db-0", "db-1", "db-2")), ""},
		"only the kubelet, three waves": {kubeletOnly(waves(3, "db-0", "db-1", "db-2")), "9 pods of statefulset/prod/db failed like this"},
		"evicted 20 times":              {setWith(29*time.Minute, 75*time.Second, 20, own), "20 pods of statefulset/prod/db failed like this"},
		"no event says why":             {setWith(29*time.Minute, 75*time.Second, 20, ""), "20 pods of statefulset/prod/db failed like this"},
		"one node again and again":      {daemon("a", "a", "a", "a"), "4 pods of daemonset/prod/agent failed like this"},
		"three pods of it, once each":   {waves(1, "db-0", "db-1", "db-2"), ""},
		"three pods of it, two waves":   {waves(2, "db-0", "db-1", "db-2"), ""},
		"three pods of it, three waves": {waves(3, "db-0", "db-1", "db-2"), "9 pods of statefulset/prod/db failed like this"},
		"evicted twice":                 {setWith(5*time.Minute, 2*time.Minute, 2, own), ""},
		"it stopped":                    {setWith(50*time.Minute, 20*time.Minute, 20, own), ""},
		"three nodes went down":         {daemon("a", "b", "c"), ""},
		"many events folded into one":   {folded(daemon("a"), "a"), "15 pods of daemonset/prod/agent failed like this"},
		"folded, of several nodes":      {folded(daemon("a", "b"), "a"), ""},
		"the version before was broken": {append(setWith(29*time.Minute, 5*time.Minute, 20, own), revisionOf("StatefulSet", "db", 4*time.Minute)), ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := scanObjects(t, Options{}, c.objs...)
			if s := textOf(r); c.want == "" && len(r.Items) > 0 || c.want != "" && (len(r.Items) != 1 || !strings.Contains(s, c.want)) {
				t.Errorf("%s", s)
			}
		})
	}
}

func losing(name, msg string, gap time.Duration, n int) (out []runtime.Object) {
	one := int32(1)
	for i := range n {
		out = append(out, pod(fmt.Sprintf("%s-%03d", name, i), of(name), evicted(time.Duration(i)*gap+2*time.Minute), func(p *corev1.Pod) {
			p.CreationTimestamp = ago(time.Duration(i)*gap + 3*time.Minute)
			p.Status.Message, p.Spec.NodeName = msg, "node-a"
		}))
	}
	return append(out, pod(name+"-now", of(name)), &appsv1.Deployment{ObjectMeta: meta(name, 24*time.Hour), Spec: appsv1.DeploymentSpec{Replicas: &one},
		Status: appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1, UpdatedReplicas: 1}})
}

func TestAPodThatFillsItsNode(t *testing.T) {
	const low = "The node was low on resource: memory. Threshold quantity: 100Mi, available: 60Mi. Container app was using %s, request is 0, has larger consumption of memory. "
	r := scanObjects(t, Options{}, losing("leak", fmt.Sprintf(low, "14Gi"), 6*time.Minute, 10)...)
	if s := textOf(r); len(r.Items) != 1 || r.Items[0].Severity != model.SevHigh || !strings.Contains(s, "failed like this") {
		t.Errorf("%s", s)
	}
	// Two evictions of each say nothing about the workload. Three workloads say something about the node.
	var objs []runtime.Object
	for _, n := range []string{"a", "b", "c"} {
		objs = append(objs, losing(n, fmt.Sprintf(low, "20Mi"), time.Minute, 2)...)
	}
	r = scanObjects(t, Options{}, append(objs, losing("leak", fmt.Sprintf(low, "14Gi"), time.Minute, 1)...)...)
	if s := textOf(r); len(r.Items) != 0 || !strings.Contains(s, "node node-a evicted pods of 4 workloads (memory)") || !strings.Contains(s, "The kubelet names deployment/prod/leak (Container app was using 14Gi") {
		t.Errorf("%s", s)
	}
	if s := textOf(scanObjects(t, Options{}, objs[:8]...)); strings.Contains(s, "evicted pods of") {
		t.Errorf("two workloads:\n%s", s)
	}
}

func TestAPodThatFailsNowAndThen(t *testing.T) {
	const own = "Pod ephemeral local storage usage exceeds the total limit of containers 10Mi. "
	r := scanObjects(t, Options{}, losing("slow", own, 16*time.Minute, 90)...)
	if s := textOf(r); len(r.Items) != 1 || r.Items[0].Severity != model.SevWarning || !strings.Contains(s, "90 pods of deployment/prod/slow failed like this") {
		t.Errorf("%s", s)
	}
	r = scanObjects(t, Options{}, losing("rare", own, 30*time.Hour, 6)...)
	if len(r.Items) != 0 {
		t.Errorf("one in 30 hours:\n%s", textOf(r))
	}
}

func TestAJobThatTriesInVain(t *testing.T) {
	job := func(st batchv1.JobStatus, running time.Duration, fails ...time.Duration) []runtime.Object {
		limit, many := int32(100), int32(50)
		j := &batchv1.Job{ObjectMeta: meta("import", 5*time.Hour), Spec: batchv1.JobSpec{BackoffLimit: &limit, Completions: &many}, Status: st}
		objs := []runtime.Object{j, pod("import-now", owner("Job", "import"), func(p *corev1.Pod) { p.CreationTimestamp = ago(running) })}
		for i, d := range fails {
			objs = append(objs, pod(fmt.Sprintf("import-%02d", i), owner("Job", "import"), func(p *corev1.Pod) {
				p.CreationTimestamp = ago(d + 30*time.Second)
				p.Status = corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app",
					State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(d)}}}}}
			}))
		}
		return objs
	}
	var many []time.Duration
	for i := range 45 {
		many = append(many, time.Duration(i)*6*time.Minute+time.Minute)
	}
	for name, c := range map[string]struct {
		objs  []runtime.Object
		fault bool
	}{
		"45 tries":                       {job(batchv1.JobStatus{Failed: 45, Active: 1}, 10*time.Second, many...), true},
		"three tries":                    {job(batchv1.JobStatus{Failed: 3, Active: 1}, 10*time.Second, time.Minute, 2*time.Minute, 3*time.Minute), true},
		"one failure 12 minutes ago":     {job(batchv1.JobStatus{Failed: 1, Active: 1}, time.Minute, 12*time.Minute), true},
		"one failure":                    {job(batchv1.JobStatus{Failed: 1, Active: 1}, time.Minute, 2*time.Minute), false},
		"two failures":                   {job(batchv1.JobStatus{Failed: 2, Active: 1}, time.Minute, 2*time.Minute, 4*time.Minute), false},
		"the third try runs for an hour": {job(batchv1.JobStatus{Failed: 2, Active: 1}, time.Hour, 61*time.Minute, 62*time.Minute), false},
		"most of the pods work":          {job(batchv1.JobStatus{Failed: 2, Succeeded: 30, Active: 1}, time.Minute, 2*time.Minute, 30*time.Minute), false},
	} {
		t.Run(name, func(t *testing.T) {
			r := scanObjects(t, Options{}, c.objs...)
			if s := textOf(r); c.fault != (len(r.Items) == 1) || !c.fault && len(r.TooEarly) != 1 {
				t.Errorf("%s", s)
			}
		})
	}
	index := "3"
	objs := job(batchv1.JobStatus{Failed: 1, Active: 1, FailedIndexes: &index}, 4*time.Hour, 3*time.Hour)
	if r := scanObjects(t, Options{}, objs...); len(r.Items) != 1 {
		t.Errorf("an index without tries left, three hours ago:\n%s", textOf(r))
	}
	r := scanObjects(t, Options{}, job(batchv1.JobStatus{Failed: 2, Active: 1}, time.Minute, 2*time.Minute, 8*time.Minute)...)
	if s := textOf(r); !strings.Contains(s, "began to fail 8 minutes ago") {
		t.Errorf("not the oldest failure:\n%s", s)
	}
}

func TestReasonsThatSayTheOpposite(t *testing.T) {
	for _, c := range []struct {
		typ, status, reason string
		age                 time.Duration
		want                verdictOf
	}{
		{"Ready", "False", "ProvisioningFailed", 50 * time.Minute, bad},
		{"Ready", "False", "InstallingFailed", 50 * time.Minute, bad},
		{"Ready", "False", "UpdatingTimedOut", 50 * time.Minute, bad},
		{"Failed", "True", "CreatingFailed", 50 * time.Minute, bad},
		{"ReconcileError", "True", "UpdatingFailed", 50 * time.Minute, bad},
		{"Ready", "False", "Incomplete", 72 * time.Hour, bad},
		{"Ready", "False", "NotCompleted", 72 * time.Hour, bad},
		{"Ready", "False", "PartiallySucceeded", 72 * time.Hour, bad},
		{"Ready", "False", "SuspendFailed", 72 * time.Hour, bad},
		{"Ready", "False", "Provisioning", 50 * time.Minute, young},
		{"Ready", "False", "ScalingOut", 50 * time.Minute, young},
		{"Ready", "False", "Completed", 72 * time.Hour, silent},
		{"Ready", "False", "Suspended", 72 * time.Hour, silent},
	} {
		u := &unstructured.Unstructured{Object: map[string]any{"kind": "Widget", "metadata": map[string]any{"creationTimestamp": now.Add(-999 * time.Hour).Format(time.RFC3339)},
			"status": map[string]any{"conditions": []any{map[string]any{"type": c.typ, "status": c.status, "reason": c.reason, "message": "quota exceeded", "lastTransitionTime": now.Add(-c.age).Format(time.RFC3339)}}}}}
		if got, _ := (Conditions{}).judge(u, now); got != c.want {
			t.Errorf("%s=%s %s since %s: verdict %v, want %v", c.typ, c.status, c.reason, c.age, got, c.want)
		}
	}
}

func TestPerconaThatStaysInitializing(t *testing.T) {
	at := func(typ string, d time.Duration) any {
		return map[string]any{"type": typ, "status": "True", "reason": "ErrorReconcile", "message": "volume cannot shrink", "lastTransitionTime": now.Add(-d).Format(time.RFC3339)}
	}
	for name, c := range map[string]struct {
		list []any
		want verdictOf
	}{
		"for three hours":              {[]any{at("error", 4*time.Hour), at("initializing", 3*time.Hour)}, bad},
		"for ten minutes":              {[]any{at("error", 4*time.Hour), at("initializing", 10*time.Minute)}, silent},
		"it was ready after the error": {[]any{at("error", 9*time.Hour), at("ready", 8*time.Hour), at("initializing", 3*time.Hour)}, silent},
	} {
		u := &unstructured.Unstructured{Object: map[string]any{"kind": "PerconaServerMongoDB", "metadata": map[string]any{"creationTimestamp": now.Add(-999 * time.Hour).Format(time.RFC3339)},
			"status": map[string]any{"state": "initializing", "conditions": c.list}}}
		if got, f := (Conditions{}).judge(u, now); got != c.want {
			t.Errorf("%s: verdict %v, want %v, %+v", name, got, c.want, f)
		}
	}
}

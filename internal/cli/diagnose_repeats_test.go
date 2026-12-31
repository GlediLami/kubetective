package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The messages are those of the kubelet in the live run of v1.7.0.
const (
	ownLimit   = "Pod ephemeral local storage usage exceeds the total limit of containers 10Mi. "
	emptyDir   = `Usage of EmptyDir volume "tmp" exceeds the limit "10Mi". `
	container1 = `Container app exceeded its local ephemeral storage limit "10Mi". `
	rejected   = "Pod was rejected: The node had condition: [DiskPressure]. "
	nodeLow    = "The node was low on resource: ephemeral-storage. Threshold quantity: 1Gi, available: 500Mi. Container app was using 900Mi, request is 0, has larger consumption of ephemeral-storage. "
)

// lost is a pod that failed so long ago.
type lost struct {
	ago             time.Duration
	reason, message string
	change          func(*corev1.Pod)
}

func evictedAt(message string, ago ...time.Duration) (out []lost) {
	for _, d := range ago {
		out = append(out, lost{d, "Evicted", message, nil})
	}
	return out
}

func every(gap, last time.Duration, n int) (out []time.Duration) {
	for i := range n {
		out = append(out, last+time.Duration(i)*gap)
	}
	return out
}

// life is 15 seconds, or less when the pod before it failed later than that. There is one
// replica, so a pod is created when the one before it is gone.
func life(l lost, pods []lost) time.Duration {
	d := 15 * time.Second
	for _, o := range pods {
		if gap := o.ago - l.ago; gap > 0 {
			d = min(d, gap)
		}
	}
	return d
}

// loses is a Deployment whose pods failed one after the other, and one pod that runs.
func loses(ready int32, pods ...lost) []runtime.Object {
	objs := healthy("own").objects()
	objs[0].(*appsv1.Deployment).Status = appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: ready, UpdatedReplicas: 1}
	old := objs[1].(*appsv1.ReplicaSet).DeepCopy()
	old.Name, old.UID = "own-old99", "r-old"
	objs = append(objs, old)
	for i, l := range pods {
		p := objs[2].(*corev1.Pod).DeepCopy()
		p.Name, p.CreationTimestamp = "own-abc12-"+string(rune('a'+i/26))+string(rune('a'+i%26)), ago(l.ago+life(l, pods))
		start := p.CreationTimestamp
		p.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: l.reason, Message: l.message, StartTime: &start,
			ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error", FinishedAt: ago(l.ago)}}}}}
		if l.change != nil {
			l.change(p)
		}
		objs = append(objs, p)
	}
	return objs
}

func scanText(t *testing.T, objs []runtime.Object) (*scan.Result, string) {
	t.Helper()
	res := scanAll(t, objs)
	var b bytes.Buffer
	res.Text(&b)
	return res, b.String()
}

// diagnoseMany is diagnose with one gap allowed: of many failed pods only the newest are
// read in full.
func diagnoseMany(t *testing.T, objs []runtime.Object, kind string) *api.InvestigationResult {
	t.Helper()
	res := investigateTarget(t, answerLogs(fake.NewSimpleClientset(objs...)), model.ResourceRef{Kind: kind, Namespace: "prod", Name: "own"})
	for _, g := range res.EvidenceGaps {
		if !strings.Contains(g.Description, "failed pods are read in full") {
			t.Fatalf("collector gap: %s", g.Description)
		}
	}
	return res
}

// v1.7.0 called this healthy: each new pod is ready at once, and is evicted seconds
// later. The times are those of deployment/disk/own in the live run.
func TestAWorkloadThatLosesOnePodAfterTheOther(t *testing.T) {
	var live []time.Duration
	for _, s := range []int{27, 43, 54, 67, 73, 89, 107, 125, 139, 353, 367, 372, 386} {
		live = append(live, time.Duration(s)*time.Second)
	}
	withNode := append(evictedAt(ownLimit, live...), lost{402 * time.Second, "Evicted", rejected, nil})
	for name, c := range map[string]struct {
		pods  []lost
		claim string
		n     string
	}{
		"own limit, live": {withNode, "Storage limit exceeded: the pod used more ephemeral storage than its limit", "13 pods of deployment/prod/own failed like this in the last 30 minutes, the last one less than a minute ago"},
		"emptyDir, live":  {evictedAt(emptyDir, 26*time.Second, 35*time.Second, 99*time.Second), `more than 10Mi to emptyDir volume "tmp"`, "3 pods of deployment/prod/own failed"},
		"one container":   {evictedAt(container1, every(9*time.Minute, 9*time.Minute, 3)...), "Storage limit exceeded", "the last one 9 minutes ago"},
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnoseMany(t, loses(1, c.pods...), "deployment")
			wantTop(t, res, model.CatStorage, c.claim)
			top := topHypothesis(res)
			if !strings.Contains(top.Claim, c.n) || !strings.Contains(top.Claim, "All replicas are ready for now, and the next pod can fail the same way") {
				t.Errorf("claim = %s", top.Claim)
			}
			if res.Incident.Status != "EVICTED" || res.Incident.Severity != model.SevHigh || res.Who == nil || res.Who.Side != model.SideWorkload {
				t.Errorf("%s %s, who %+v", res.Incident.Status, res.Incident.Severity, res.Who)
			}
			r, text := scanText(t, loses(1, c.pods...))
			if len(r.Items) != 1 || r.Items[0].Status != "EVICTED" || r.Items[0].Severity != model.SevHigh {
				t.Fatalf("scan:\n%s", text)
			}
			for _, want := range []string{"deployment/prod/own  (", "pods failed, ready for now)", c.claim, c.n} {
				if !strings.Contains(text, want) {
					t.Errorf("no %q in\n%s", want, text)
				}
			}
			t.Log(text)
		})
	}
}

func TestAContainerThatEndsAgainAndAgain(t *testing.T) {
	var pods []lost
	for _, d := range every(time.Minute, time.Minute, 4) {
		pods = append(pods, lost{ago: d})
	}
	res := diagnoseMany(t, loses(1, pods...), "deployment")
	text := res.Incident.Note
	if top := topHypothesis(res); top != nil {
		text = top.Claim
	}
	if res.Incident.Severity != model.SevHigh || !strings.Contains(text, "4 pods of deployment/prod/own failed like this") {
		t.Errorf("%+v, %s", res.Incident, text)
	}
	if r, text := scanText(t, loses(1, pods...)); len(r.Items) != 1 || !strings.Contains(text, "4 pods of deployment/prod/own failed like this") {
		t.Errorf("scan:\n%s", text)
	}
}

func TestFailedPodsThatAreOver(t *testing.T) {
	stopped := func(reason, message string) (out []lost) {
		for _, d := range every(time.Minute, time.Minute, 5) {
			out = append(out, lost{d, reason, message, nil})
		}
		return out
	}
	disrupted := stopped("", "")
	for i := range disrupted {
		disrupted[i].change = func(p *corev1.Pod) {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: "DeletionByTaintManager"}}
		}
	}
	before := evictedAt(ownLimit, every(20*time.Second, 2*time.Minute, 9)...)
	for i := range before {
		before[i].change = func(p *corev1.Pod) {
			p.Labels = map[string]string{"app": "own", "pod-template-hash": "old99"}
			p.OwnerReferences = []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "own-old99", UID: "r-old"}}
		}
	}
	for name, pods := range map[string][]lost{
		"one eviction":            evictedAt(ownLimit, time.Minute),
		"two evictions":           evictedAt(ownLimit, time.Minute, 2*time.Minute),
		"two of its own, one old": evictedAt(ownLimit, time.Minute, 2*time.Minute, 40*time.Minute),
		"the loop stopped":        evictedAt(ownLimit, every(10*time.Second, 11*time.Minute, 20)...),
		"the node was low twice":  evictedAt(nodeLow, time.Minute, 2*time.Minute),
		"the node rejects them":   stopped("Evicted", rejected),
		"preempted":               stopped("Preempting", "Preempted in order to admit critical pod"),
		"the node was shut down":  stopped("Terminated", "Pod was terminated in response to imminent node shutdown."),
		"stopped by a taint":      disrupted,
		"fixed by a rollout":      before,
	} {
		t.Run(name, func(t *testing.T) {
			res := diagnose(t, fake.NewSimpleClientset(loses(1, pods...)...), "deployment", "own")
			if len(res.Hypotheses) > 0 || len(res.Incident.Unexplained) > 0 || res.Incident.Severity != model.SevInfo || !strings.Contains(res.Incident.Note, "all replicas are ready without it") {
				t.Errorf("%+v", res.Incident)
			}
			if r, text := scanText(t, loses(1, pods...)); len(r.Items) != 0 {
				t.Errorf("scan:\n%s", text)
			}
		})
	}
}

// A StatefulSet and a DaemonSet own their pods directly.
func TestAStatefulSetThatLosesOnePodAfterTheOther(t *testing.T) {
	objs := loses(1, evictedAt(ownLimit, every(20*time.Second, time.Minute, 5)...)...)
	one := int32(1)
	kept := []runtime.Object{&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "own", Namespace: "prod", UID: "s1", CreationTimestamp: ago(time.Hour)}, Spec: appsv1.StatefulSetSpec{Replicas: &one}, Status: appsv1.StatefulSetStatus{Replicas: 1, ReadyReplicas: 1}}}
	for _, o := range objs {
		if p, ok := o.(*corev1.Pod); ok {
			p.OwnerReferences, p.Labels = []metav1.OwnerReference{{Kind: "StatefulSet", Name: "own", UID: "s1"}}, map[string]string{"controller-revision-hash": "own-6d5"}
			kept = append(kept, p)
		}
	}
	res := diagnoseMany(t, kept, "statefulset")
	wantTop(t, res, model.CatStorage, "5 pods of statefulset/prod/own failed like this")
	if r, text := scanText(t, kept); len(r.Items) != 1 {
		t.Errorf("scan:\n%s", text)
	}
}

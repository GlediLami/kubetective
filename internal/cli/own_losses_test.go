package cli

import (
	"context"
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
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/alertgroup"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
)

func underPressure(n *corev1.Node) {
	n.Status.Conditions[0].Type, n.Status.Conditions[0].Status, n.Status.Conditions[0].LastTransitionTime = corev1.NodeMemoryPressure, corev1.ConditionTrue, ago(20*time.Minute)
}

// setLosing is a StatefulSet whose pods only events tell about. Its pod is up on node.
func setLosing(name, node, message string) []runtime.Object {
	one := int32(1)
	p := healthy(name).objects()[2].(*corev1.Pod)
	p.Name, p.CreationTimestamp, p.Spec.NodeName = name+"-0", ago(70*time.Second), node
	p.OwnerReferences = []metav1.OwnerReference{{Kind: "StatefulSet", Name: name, UID: "s", Controller: ptr(true)}}
	p.Labels = map[string]string{"app": name}
	p.Status.StartTime = &p.CreationTimestamp
	p.Status.ContainerStatuses[0].State = running(true, time.Minute)
	ev := func(kind, about, reason, msg string) *corev1.Event {
		return &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: about + reason, Namespace: "prod"}, InvolvedObject: corev1.ObjectReference{Kind: kind, Namespace: "prod", Name: about}, Reason: reason, Message: msg, Type: "Warning", Count: 20,
			Source: corev1.EventSource{Host: "node-a"}, FirstTimestamp: ago(29 * time.Minute), LastTimestamp: ago(75 * time.Second)}
	}
	return []runtime.Object{p, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", UID: "s", CreationTimestamp: ago(24 * time.Hour)}, Spec: appsv1.StatefulSetSpec{Replicas: &one}, Status: appsv1.StatefulSetStatus{Replicas: 1, ReadyReplicas: 1}},
		ev("Pod", name+"-0", "Evicted", message), ev("StatefulSet", name, "RecreatingFailedPod", "StatefulSet prod/"+name+" is recreating failed Pod "+name+"-0")}
}

// kubeletOnly is a cluster like Kubernetes 1.36, whose controller deletes the failed pod
// without an event.
func kubeletOnly(objs []runtime.Object) []runtime.Object {
	return slices.DeleteFunc(objs, func(o runtime.Object) bool { e, ok := o.(*corev1.Event); return ok && e.Reason != "Evicted" })
}

// A workload that ends its own pods keeps its cause on a node with pressure, also when its
// pod is up there now. One that the node only evicted does not.
func TestOwnLossesOnANodeUnderPressure(t *testing.T) {
	eater, small := fmt.Sprintf(memoryLow, "14Gi", "0"), fmt.Sprintf(memoryLow, "20Mi", "0")
	for name, c := range map[string]struct {
		message string
		own     bool
		cat     model.HypothesisCategory
	}{
		"its own limit":       {ownLimit, true, model.CatStorage},
		"it fills the node":   {eater, true, model.CatNode},
		"it was only evicted": {small, false, model.CatNode},
	} {
		for _, kind := range []string{"deployment", "statefulset", "statefulset without events of its controller"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				kind, _, quiet := strings.Cut(kind, " ")
				objs, ws := downNode()
				objs[0] = goodNode("node-a", underPressure)
				if kind == "deployment" {
					own := loses(1, evictedAt(c.message, every(2*time.Minute, time.Minute, 4)...)...)
					for _, o := range own {
						if p, ok := o.(*corev1.Pod); ok {
							p.Spec.NodeName = "node-a"
						}
					}
					objs = append(objs, own...)
				} else {
					objs = append(objs, setLosing("own", "node-a", c.message)...)
				}
				if quiet {
					objs = kubeletOnly(objs)
				}
				k := cluster(objs, ws...)
				res := investigateTarget(t, answerLogs(k), model.ResourceRef{Kind: kind, Namespace: "prod", Name: "own"})
				blamed := slices.ContainsFunc(res.Hypotheses, func(h model.Hypothesis) bool { return strings.HasPrefix(h.ID, "nodepressure.") })
				if top := topHypothesis(res); top == nil || top.Category != c.cat || blamed == c.own {
					t.Errorf("node blamed %v, top %+v", blamed, top)
				}
				r, text := scanOf(t, k, nil)
				if len(r.Items) != 3 || len(r.Groups) != 1 || slices.Contains(r.Groups[0].Workloads, kind+"/prod/own") == c.own {
					t.Errorf("%s", text)
				}
			})
		}
	}
}

// The rule about "only on this node" asks whether a workload ends its own pods.
func TestNodeReportKnowsLossesAndJobs(t *testing.T) {
	jobs := func(failed int) []runtime.Object {
		limit := int32(100)
		objs := []runtime.Object{&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "own", Namespace: "prod", UID: "j", CreationTimestamp: ago(time.Hour)}, Spec: batchv1.JobSpec{BackoffLimit: &limit}, Status: batchv1.JobStatus{Failed: int32(failed), Active: 2}}}
		add := func(name, node string, created time.Duration, st corev1.PodStatus) {
			objs = append(objs, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: ago(created), OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: "own", UID: "j", Controller: ptr(true)}}},
				Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "app", Image: "own:1"}}}, Status: st})
		}
		for i := range failed {
			at := time.Duration(i+1) * 2 * time.Minute
			add(fmt.Sprint("own-", i), "node-b", at+30*time.Second, corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", FinishedAt: ago(at)}}}}})
		}
		add("own-up", "node-b", 5*time.Minute, healthy("own").status)
		add("own-bad", "node-a", 10*time.Minute, crashing("own").status)
		return objs
	}
	set := func(message string) []runtime.Object {
		objs := setLosing("own", "node-b", message)
		bad := objs[0].(*corev1.Pod).DeepCopy()
		bad.Name, bad.Spec.NodeName, bad.Status, bad.CreationTimestamp = "own-1", "node-a", crashing("own").status, ago(10*time.Minute)
		return append(objs, bad)
	}
	for name, c := range map[string]struct {
		objs []runtime.Object
		node bool
	}{
		"a StatefulSet over its limit":  {set(ownLimit), false},
		"a StatefulSet, no other event": {kubeletOnly(set(ownLimit)), false},
		"a StatefulSet that is evicted": {set(fmt.Sprintf(memoryLow, "20Mi", "0")), true},
		"a Job that tries in vain":      {jobs(3), false},
		"a Job with one failure":        {jobs(1), true},
	} {
		t.Run(name, func(t *testing.T) {
			k := nodeCluster(append(c.objs, goodNode("node-a", nil), goodNode("node-b", nil), copyOn("node-b", healthy("api"))), crashing("api"))
			top := topHypothesis(diagnoseNodeOn(t, "node-a", k))
			if (top != nil && strings.Contains(top.Claim, "fail only on node node-a")) != c.node {
				t.Errorf("top = %+v", top)
			}
		})
	}
}

// A StatefulSet that ends its own pods is another matter than the node in the same alert.
func TestLossesInAnswersToManyAlerts(t *testing.T) {
	objs, ws := downNode()
	objs[0] = goodNode("node-a", underPressure)
	own := loses(1, evictedAt(fmt.Sprintf(memoryLow, "14Gi", "0"), every(2*time.Minute, time.Minute, 4)...)...)
	k := cluster(append(objs, own...), ws...)
	db := cluster(kubeletOnly(append(objs, setLosing("own", "node-a", ownLimit)...)), ws...)
	set := `{"status":"firing","labels":{"alertname":"KubeStatefulSetReplicasMismatch","namespace":"prod","statefulset":"own","severity":"warning"}}`
	workload := `{"status":"firing","labels":{"alertname":"KubeDeploymentReplicasMismatch","namespace":"prod","deployment":"own","severity":"warning"}}`
	pod := strings.ReplaceAll(podAlert("own"), "own-abc12-x1", "own-abc12-aa")
	for name, c := range map[string]struct {
		k          *fake.Clientset
		last, want string
	}{
		"the workload":  {k, workload, "used much more than it asked for"},
		"a failed pod":  {k, pod, "used much more than it asked for"},
		"a StatefulSet": {db, set, "Storage limit exceeded"},
	} {
		p, err := alert.Parse(alert.Alertmanager, []byte(`{"alerts":[`+podAlert("api")+","+podAlert("web")+","+c.last+`]}`))
		if err != nil {
			t.Fatal(err)
		}
		ans, err := alertgroup.Run(context.Background(), p, alertgroup.Options{Investigate: answers(c.k)})
		if err != nil {
			t.Fatal(err)
		}
		g, text := ans.Group, report.Group(ans.Group, ans.Results[0].Meta, nil)
		if len(g.Causes) != 1 || len(g.Causes[0].Explains) != 2 || len(g.NotExplained) != 1 || !strings.Contains(text, c.want) {
			t.Errorf("%s: %s", name, text)
		}
	}
}

// Most pods are read only in short. The rounds, the times and the text of the kubelet of
// each one still count.
func TestRoundsOfPodsThatAreReadInShort(t *testing.T) {
	// The newest three and the oldest were evicted by the node, the 20 between by a limit.
	pods := evictedAt(nodeLow, 20*time.Second, 40*time.Second, 60*time.Second)
	pods = append(pods, evictedAt(ownLimit, every(time.Minute, 2*time.Minute, 20)...)...)
	pods = append(pods, evictedAt(nodeLow, 25*time.Minute)...)
	res := diagnoseMany(t, loses(1, pods...), "deployment")
	wantTop(t, res, model.CatStorage, "24 pods of deployment/prod/own failed like this in the last 30 minutes, the last one less than a minute ago")
	// Ten replicas that failed at once are one round, however many there are.
	if res := diagnoseMany(t, loses(1, waves(ownLimit, 10, 2*time.Minute)...), "deployment"); topHypothesis(res) != nil || res.Incident.Severity != model.SevInfo {
		t.Errorf("one round: %+v", topHypothesis(res))
	}
}

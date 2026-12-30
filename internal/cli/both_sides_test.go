package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/alertgroup"
	"github.com/GlediLami/kubetective/internal/changes"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
)

// slowStart runs for up, and its startup probe gives it 10 minutes.
func slowStart(name string, up time.Duration) workload {
	w := notReady(name, nil)
	w.age, w.spec.NodeName = up+5*time.Second, "node-a"
	w.spec.Containers[0].StartupProbe = &corev1.Probe{PeriodSeconds: 10, FailureThreshold: 60, ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"up"}}}}
	w.status.Conditions[0].LastTransitionTime = ago(up)
	w.status.ContainerStatuses[0].State = running(false, up)
	return w
}

func alertsAbout(t *testing.T, c *fake.Clientset, names ...string) (*model.AlertGroup, string) {
	t.Helper()
	var list []string
	for _, n := range names {
		list = append(list, podAlert(n))
	}
	return alertsWith(t, c, list...)
}

func alertsWith(t *testing.T, c *fake.Clientset, list ...string) (*model.AlertGroup, string) {
	t.Helper()
	p, err := alert.Parse(alert.Alertmanager, []byte(`{"alerts":[`+strings.Join(list, ",")+`]}`))
	if err != nil {
		t.Fatal(err)
	}
	ans, err := alertgroup.Run(context.Background(), p, alertgroup.Options{Investigate: answers(c)})
	if err != nil {
		t.Fatal(err)
	}
	return ans.Group, report.Group(ans.Group, ans.Results[0].Meta, nil)
}

// finishedJob has one pod that failed on node-a and one that did the work.
func finishedJob() []runtime.Object {
	objs := failedJob("reindex", "", corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 1})
	j := objs[0].(*batchv1.Job)
	j.OwnerReferences, j.Status = nil, batchv1.JobStatus{Failed: 1, Succeeded: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}
	return objs
}

// A pod that is no fault is none for the node either.
func TestNodeWithLeftoversAndStarts(t *testing.T) {
	at := func(node string, w workload) *corev1.Pod { return copyOn(node, w) }
	for name, c := range map[string]struct {
		up     time.Duration
		blamed bool
	}{"within the startup probe": {2 * time.Minute, false}, "later than that": {20 * time.Minute, true}} {
		objs := append(finishedJob(), goodNode("node-a", nil), goodNode("node-b", nil))
		for _, n := range []string{"api", "web"} {
			objs = append(objs, at("node-a", slowStart(n, c.up)), at("node-b", healthy(n)))
		}
		res := diagnoseNodeOn(t, "node-a", nodeCluster(objs))
		if got := topHypothesis(res) != nil; got != c.blamed {
			t.Errorf("%s: %+v", name, res.Hypotheses)
		}
		gaps := fmt.Sprint(res.EvidenceGaps)
		if strings.Contains(gaps, "too early to judge: the pods prod/") == c.blamed || strings.Contains(gaps, "reindex") {
			t.Errorf("%s: %s", name, gaps)
		}
	}
}

// Alerts about such pods share no cause with the ones that are broken.
func TestAlertsAboutLeftoversAndStarts(t *testing.T) {
	objs, ws := downNode()
	slow := slowStart("slow", 2*time.Minute)
	slow.spec.NodeName = "node-b"
	g, text := alertsAbout(t, cluster(objs, append(ws, slow)...), "api", "web", "slow")
	if len(g.Causes) != 1 || len(g.Causes[0].Explains) != 2 || len(g.NotExplained) != 1 {
		t.Fatalf("%s", text)
	}
	if why := g.NotExplained[0].Reason; !strings.HasPrefix(why, "too early to say. ") || !strings.Contains(why, "is still starting, and that is not a fault yet") {
		t.Errorf("%s", why)
	}
	p := &alert.Payload{Kind: alert.Alertmanager, Alerts: []alert.Single{{Name: "KubeJobFailed", Target: model.ResourceRef{Kind: "job", Namespace: "prod", Name: "reindex"}}}}
	p.Target, p.AlertName = p.Alerts[0].Target, p.Alerts[0].Name
	ans, err := alertgroup.Run(context.Background(), p, alertgroup.Options{Investigate: answers(cluster(finishedJob()))})
	if err != nil {
		t.Fatal(err)
	}
	if len(ans.Group.Causes) != 0 || !strings.Contains(ans.Group.NotExplained[0].Reason, "and the Job finished its work") {
		t.Errorf("%+v", ans.Group)
	}
}

// The list of changes is about objects, so a pod that failed or starts adds nothing.
func TestChangesWithLeftoversAndStarts(t *testing.T) {
	list := func(more ...runtime.Object) string {
		l, err := changes.List(context.Background(), cluster(append(more, goodNode("node-a", nil)), healthy("api")), changes.Options{Now: testNow, Since: time.Hour})
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		l.Text(&b)
		return b.String()
	}
	if with, without := list(finishedJob()[1], copyOn("node-a", slowStart("slow", 2*time.Minute))), list(); with != without {
		t.Errorf("with:\n%s\nwithout:\n%s", with, without)
	}
}

// Pods that a node ended are no fault once others do their work. The node still is one.
func TestLeftoversOfANodeThatIsNotWell(t *testing.T) {
	const full = "The node was low on resource: ephemeral-storage."
	pressed := func(status corev1.ConditionStatus) *corev1.Node {
		return goodNode("node-a", func(n *corev1.Node) {
			n.Status.Conditions[1].Status, n.Status.Conditions[1].LastTransitionTime = status, ago(4*time.Minute)
		})
	}
	down := goodNode("node-a", readiness(corev1.ConditionUnknown, "NodeStatusUnknown", "Kubelet stopped posting node status."))
	for name, c := range map[string]struct {
		node *corev1.Node
		note string
	}{
		"the disk is full":         {pressed(corev1.ConditionTrue), "Pod api-abc12-old ended on node node-a, which reports DiskPressure now. Next: kubetective investigate node/node-a"},
		"the node does not report": {down, "Pod api-abc12-old ended on node node-a, which is not ready now. Next: kubetective investigate node/node-a"},
		"the disk has room again":  {pressed(corev1.ConditionFalse), ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := healthy("api")
			w.spec.NodeName = "node-b"
			objs := append(w.objects(), c.node, goodNode("node-b", nil))
			objs[0].(*appsv1.Deployment).Status = appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
			old := objs[2].(*corev1.Pod).DeepCopy()
			old.Name, old.Spec.NodeName = "api-abc12-old", "node-a"
			old.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: full, StartTime: ptr(ago(time.Hour)), Conditions: []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, LastTransitionTime: ago(3 * time.Minute)}}}
			k := cluster(append(objs, old))
			res := diagnose(t, k, "deployment", "api")
			if note := res.Incident.Note; topHypothesis(res) != nil || res.Incident.Severity != model.SevInfo || res.Who != nil || len(res.Dependents) > 0 ||
				!strings.Contains(note, "all replicas are ready without it") || !strings.HasSuffix(note, c.note) || c.note == "" && strings.Contains(note, "node-a") {
				t.Errorf("%+v %+v", topHypothesis(res), res.Incident)
			}
			if c.note != "" {
				if top := topHypothesis(diagnoseNodeOn(t, "node-a", k)); top == nil || !strings.Contains(top.Claim, "node-a") {
					t.Errorf("the node itself: %+v", top)
				}
			}
			if _, text := scanOf(t, k, nil); strings.Contains(text, "kubetective investigate node/node-a") != (c.note != "") {
				t.Errorf("%s", text)
			}
		})
	}
}

// Only the pods that a node ended stand next to its name, and a node that a pod is on now
// is still its problem.
func TestWhatANodeDidNotEnd(t *testing.T) {
	pressed := goodNode("node-a", func(n *corev1.Node) {
		n.Status.Conditions[1].Status, n.Status.Conditions[1].LastTransitionTime = corev1.ConditionTrue, ago(4*time.Minute)
	})
	target := func(reason string) func(*corev1.PodStatus) {
		return func(s *corev1.PodStatus) {
			s.Reason, s.Conditions = "", []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: reason, LastTransitionTime: ago(3 * time.Minute)}}
		}
	}
	says := func(msg string) func(*corev1.PodStatus) { return func(s *corev1.PodStatus) { s.Message = msg } }
	for name, c := range map[string]struct {
		change func(*corev1.PodStatus)
		node   bool
	}{
		"the disk of the node": {says("The node was low on resource: ephemeral-storage. Threshold quantity: 1Gi, available: 1Mi. Container app was using 3Gi, which exceeds its request of 0. "), true},
		"refused by the node":  {says("The node had condition: [DiskPressure]. "), true},
		"a shutdown": {func(s *corev1.PodStatus) {
			s.Reason, s.Message = "Terminated", "Pod was terminated in response to imminent node shutdown."
		}, true},
		"the node was gone":       {target("DeletionByPodGC"), true},
		"its own limit":           {says("Pod ephemeral local storage usage exceeds the total limit of containers 10Mi. "), false},
		"the limit of its volume": {says(`Usage of EmptyDir volume "m" exceeds the limit "10Mi". `), false},
		"a limit of a container":  {says(`Container app exceeded its local ephemeral storage limit "10Mi". `), false},
		"a preemption":            {target("PreemptionByScheduler"), false},
		"a drain":                 {target("EvictionByEvictionAPI"), false},
	} {
		t.Run(name, func(t *testing.T) {
			w := healthy("api")
			w.spec.NodeName = "node-b"
			objs := append(w.objects(), pressed, goodNode("node-b", nil))
			objs[0].(*appsv1.Deployment).Status = appsv1.DeploymentStatus{Replicas: 1, ReadyReplicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
			old := objs[2].(*corev1.Pod).DeepCopy()
			old.Name, old.Spec.NodeName = "api-abc12-old", "node-a"
			old.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", StartTime: ptr(ago(time.Hour))}
			c.change(&old.Status)
			k := cluster(append(objs, old))
			res := diagnose(t, k, "deployment", "api")
			if topHypothesis(res) != nil || strings.Contains(res.Incident.Note, "investigate node/node-a") != c.node {
				t.Errorf("%+v %+v", topHypothesis(res), res.Incident)
			}
			if _, text := scanOf(t, k, nil); strings.Contains(text, "investigate node/node-a") != c.node {
				t.Errorf("%s", text)
			}
		})
	}
	// Its new pod is on the same node.
	w := notReady("api", nil)
	objs := append(w.objects(), pressed)
	old := objs[2].(*corev1.Pod).DeepCopy()
	old.Name, old.Status = "api-abc12-old", corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "The node was low on resource: ephemeral-storage.", StartTime: ptr(ago(time.Hour))}
	wantTop(t, diagnose(t, cluster(append(objs, old)), "deployment", "api"), model.CatNode, "Node ran out of ephemeral-storage")
}

func aboutNode(node, reason, msg string, d time.Duration) *corev1.Event {
	e := event(node, reason, msg, 1)
	e.Namespace, e.LastTimestamp = "default", ago(d)
	e.InvolvedObject = corev1.ObjectReference{Kind: "Node", Name: node, UID: "node"}
	return e
}

// What the node says about a SIGKILL replaces "the API does not show it", when it fits
// in time.
func TestSIGKILLThatTheNodeExplains(t *testing.T) {
	const open = "The API does not show what sends the signal"
	const victim = "System OOM encountered, victim process: importer, pid: 4711"
	pressed := goodNode("node-a", func(n *corev1.Node) {
		n.Status.Conditions[0].Status, n.Status.Conditions[0].LastTransitionTime = "True", ago(4*time.Minute)
	})
	later := goodNode("node-a", func(n *corev1.Node) {
		n.Status.Conditions[0].Status, n.Status.Conditions[0].LastTransitionTime = "True", ago(3*time.Minute)
	})
	elsewhere := goodNode("node-b", func(n *corev1.Node) { n.Status.Conditions[0].Status = "True" })
	for name, c := range map[string]struct {
		restarts int32
		extra    []runtime.Object
		claim    string
		side     model.Side
	}{
		"the node ran out of memory":            {6, []runtime.Object{aboutNode("node-a", "SystemOOM", victim, 25*time.Second)}, "Node node-a ran out of memory, and its kernel most likely killed container app", model.SidePlatform},
		"that was 20 minutes earlier":           {6, []runtime.Object{aboutNode("node-a", "SystemOOM", victim, 20*time.Minute)}, open, model.SideUnclear},
		"that was another node":                 {6, []runtime.Object{aboutNode("node-b", "SystemOOM", victim, 25*time.Second)}, open, model.SideUnclear},
		"the node restarted":                    {1, []runtime.Object{aboutNode("node-a", "Rebooted", "Node node-a has been rebooted", 5*time.Second)}, "Container app most likely got SIGKILL (exit code 137) because node node-a restarted", model.SidePlatform},
		"one restart explains no six kills":     {6, []runtime.Object{aboutNode("node-a", "Rebooted", "Node node-a has been rebooted", 5*time.Second)}, open, model.SideUnclear},
		"the node is short of memory":           {6, []runtime.Object{pressed}, "Node node-a is short of memory (MemoryPressure), and container app most likely got SIGKILL", model.SidePlatform},
		"it is short of memory only since then": {6, []runtime.Object{later}, open, model.SideUnclear},
		"another node is short of memory":       {6, []runtime.Object{elsewhere}, open, model.SideUnclear},
		"another event of the node":             {6, []runtime.Object{aboutNode("node-a", "NodeHasSufficientMemory", "fine", 25*time.Second)}, open, model.SideUnclear},
	} {
		t.Run(name, func(t *testing.T) {
			end := 20 * time.Second
			if strings.Contains(name, "only since then") {
				end = 6 * time.Minute
			}
			w := healthy("importer")
			w.age, w.spec.NodeName = 9*time.Minute, "node-a"
			w.status.ContainerStatuses[0] = corev1.ContainerStatus{Name: "app", RestartCount: c.restarts, State: waiting("CrashLoopBackOff", "back-off"),
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error", StartedAt: ago(end + time.Minute), FinishedAt: ago(end)}}}
			res := said(t, append(adds(w, func(*corev1.Pod) {}), c.extra...), nil, "deployment", "importer")
			top := topHypothesis(res)
			if top == nil || !strings.Contains(top.Claim, c.claim) || c.claim != open && strings.Contains(top.Claim, open) {
				t.Fatalf("top = %+v", top)
			}
			if res.Who.Side != c.side {
				t.Errorf("who = %+v", res.Who)
			}
			if got := strings.Contains(topAction(res), "kubetective investigate node/node-a"); got != (c.claim != open) {
				t.Errorf("next = %s", topAction(res))
			}
		})
	}
}

// waitsFor is a workload whose pod no scheduler has looked at.
func waitsFor(name, scheduler string) []runtime.Object {
	w := healthy(name)
	w.age, w.spec.SchedulerName = 5*time.Minute, scheduler
	w.status = corev1.PodStatus{Phase: corev1.PodPending}
	return adds(w, func(p *corev1.Pod) { p.Spec.NodeName, p.Status.StartTime = "", nil })
}

// Without a scheduler every new pod waits. That is one problem.
func TestNoSchedulerIsOneCause(t *testing.T) {
	api := controlPlanePod("kube-apiserver", corev1.ConditionTrue)
	broken := controlPlanePod("kube-scheduler", corev1.ConditionFalse)
	broken.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "kube-scheduler", RestartCount: 4, State: waiting("CrashLoopBackOff", "back-off")}}
	names := []string{"a", "b", "c"}
	for name, c := range map[string]struct {
		objs       []runtime.Object
		schedulers [3]string
		cause      string // of the group
		members    int
		text, next string
		side       model.Side
	}{
		"it is gone":              {[]runtime.Object{api}, [3]string{}, "scheduler/default-scheduler", 3, "no pod of kube-scheduler is there", "start kube-scheduler again", model.SidePlatform},
		"it crashes":              {[]runtime.Object{api, broken}, [3]string{}, "scheduler/default-scheduler", 3, "Its pod kube-scheduler-cp in kube-system is not ready", "kubectl logs -n kube-system -l component=kube-scheduler", model.SidePlatform},
		"a managed cluster":       {nil, [3]string{}, "scheduler/default-scheduler", 3, "They ask for the scheduler default-scheduler", "ask who runs the control plane", model.SidePlatform},
		"two ask for another one": {nil, [3]string{"volcano", "volcano", ""}, "scheduler/volcano", 2, "They ask for the scheduler volcano", "check that the scheduler volcano runs, or correct schedulerName in the workloads", model.SideUnclear},
		"each asks for its own":   {nil, [3]string{"volcano", "yunikorn", ""}, "", 0, "", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			objs := append([]runtime.Object{goodNode("node-a", nil)}, c.objs...)
			for i, n := range names {
				objs = append(objs, waitsFor(n, c.schedulers[i])...)
			}
			k := cluster(objs)
			r, text := scanOf(t, k, nil)
			g, answer := alertsAbout(t, k, names...)
			if c.cause == "" {
				if len(r.Groups) != 0 || len(g.Causes) != 0 {
					t.Errorf("%s\n%s", text, answer)
				}
				return
			}
			if len(r.Groups) != 1 || len(g.Causes) != 1 {
				t.Fatalf("%d groups, %d causes\n%s\n%s\n%+v", len(r.Groups), len(g.Causes), text, answer, topHypothesis(diagnose(t, k, "deployment", "a")).Score)
			}
			x, s := r.Groups[0], g.Causes[0]
			if x.ID != c.cause || len(x.Workloads) != c.members || !strings.Contains(x.Text, c.text) || !strings.Contains(x.Next, c.next) || x.Who.Side != c.side {
				t.Errorf("group %+v, who %+v", x, x.Who)
			}
			if s.ID != c.cause || len(s.Explains) != c.members || s.Text+s.Next != strings.TrimPrefix(x.Text, x.Text[:strings.Index(x.Text, "because ")+8])+x.Next || s.Who.Side != c.side {
				t.Errorf("cause %+v, who %+v", s, s.Who)
			}
			if (x.Root != "") != (name == "it crashes") {
				t.Errorf("root %q\n%s", x.Root, text)
			}
		})
	}
	// A scheduler that finds no room has looked, and each pod asks for something else.
	objs := []runtime.Object{goodNode("node-a", nil)}
	for _, n := range names {
		objs = append(append(objs, waitsFor(n, "")...), event(n+"-abc12-x1", "FailedScheduling", "0/1 nodes are available: 1 Insufficient cpu.", 3))
	}
	if r, text := scanOf(t, cluster(objs), nil); len(r.Groups) != 0 || len(r.Items) != 3 {
		t.Errorf("%s", text)
	}
}

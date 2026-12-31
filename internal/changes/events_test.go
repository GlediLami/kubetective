package changes

import (
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

const combined = "(combined from similar events): "

// counted is an event that stands for several ones.
func counted(e *corev1.Event, n int32, first time.Duration) *corev1.Event {
	e.Count, e.FirstTimestamp = n, ago(first)
	return e
}

func scaled(name, message string, age time.Duration) *corev1.Event {
	return event("Deployment", name, "ScalingReplicaSet", message, age)
}

func rolling(name, reason string, age time.Duration) *appsv1.Deployment {
	d := deployment(name, 48*time.Hour)
	d.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Reason: reason, LastUpdateTime: ago(age)}}
	return d
}

// After about ten different events Kubernetes keeps one for all later ones. It has the
// text of the last one and a count.
func TestCombinedEvents(t *testing.T) {
	const done, going = "NewReplicaSetAvailable", "ReplicaSetUpdated"
	const lost = " more scale event(s). Kubernetes combined them with a later one, and only that one has its text. When is not known, only that it was after "
	two := func(d *appsv1.Deployment, age time.Duration) []runtime.Object {
		return []runtime.Object{d, replicaSet("web", "web-a", 1, 48*time.Hour, template("web:1")), replicaSet("web", "web-b", 2, age, template("web:2"))}
	}
	for name, tt := range map[string]struct {
		objs       []runtime.Object
		since      time.Duration
		want, more string
	}{
		"a scaling by hand": {append(two(rolling("web", done, 9*time.Hour), 10*time.Hour), counted(scaled("web", combined+"Scaled down replica set web-b from 12 to 1", 5*time.Minute), 4, 6*time.Minute)), 0,
			"11:55 deployment/prod/web scaled from 12 to 1 replicas", "deployment/prod/web 3" + lost + "2026-10-01 11:54 UTC and not after 2026-10-01 11:55 UTC"},
		"the last one only": {append(two(rolling("web", done, 9*time.Hour), 10*time.Hour), counted(scaled("web", combined+"Scaled down replica set web-b from 12 to 1", 5*time.Minute), 1, 5*time.Minute)), 0,
			"11:55 deployment/prod/web scaled from 12 to 1 replicas", ""},
		"before the window": {append(two(rolling("web", done, 9*time.Hour), 10*time.Hour), counted(scaled("web", combined+"Scaled down replica set web-b from 12 to 1", 5*time.Hour), 4, 6*time.Hour)), 0, "", ""},
		"a slow rollout": {append(two(rolling("web", going, 2*time.Minute), 32*time.Minute), counted(scaled("web", combined+"Scaled down replica set web-a from 5 to 4", 2*time.Minute), 20, 30*time.Minute)), 10 * time.Minute,
			"11:58 deployment/prod/web the rollout of revision 2 still went on. It began at 2026-10-01 11:28 UTC", "deployment/prod/web 19" + lost + "2026-10-01 11:30 UTC and not after 2026-10-01 11:58 UTC"},
		"a slow rollout without any event": {two(rolling("web", going, 2*time.Minute), 32*time.Minute), 10 * time.Minute,
			"11:58 deployment/prod/web the rollout of revision 2 still went on. It began at 2026-10-01 11:28 UTC", ""},
		"a slow rollout that ended": {two(rolling("web", done, 2*time.Minute), 32*time.Minute), 10 * time.Minute,
			"11:58 deployment/prod/web the rollout of revision 2 ended. It began at 2026-10-01 11:28 UTC", ""},
		"a rollout that was over": {two(rolling("web", done, 20*time.Minute), 32*time.Minute), 10 * time.Minute, "", ""},
		"a rollback": {[]runtime.Object{rolling("web", done, 8*time.Minute), replicaSet("web", "web-a", 3, 48*time.Hour, template("web:1")), replicaSet("web", "web-b", 2, 10*time.Hour, template("web:2")),
			counted(scaled("web", combined+"Scaled up replica set web-a from 0 to 1", 9*time.Minute), 2, 10*time.Minute)}, 0,
			"11:51 deployment/prod/web went back to an older version, now revision 3: image of app: web:2 to web:1", "deployment/prod/web 1" + lost + "2026-10-01 11:50 UTC and not after 2026-10-01 11:51 UTC"},
		// A later event of another ReplicaSet would show a rollout. It can be a lost one.
		"what is lost makes the last one unclear": {append(two(deployment("web", 48*time.Hour), 10*time.Hour), scaled("web", "Scaled down replica set web-b from 5 to 4", 20*time.Minute), counted(scaled("web", combined+"Scaled down replica set web-b from 3 to 2", 5*time.Minute), 9, 15*time.Minute)), 0,
			"11:55 deployment/prod/web scaled from 3 to 2 replicas\n11:40 deployment/prod/web hint: the pods of one of its versions went to 4, and whether that is a rollout or the size of the Deployment is not known",
			"deployment/prod/web 8" + lost + "2026-10-01 11:45 UTC and not after 2026-10-01 11:55 UTC"},
		// The same text twice is one object with two times.
		"the same scaling again": {append(two(rolling("web", done, 9*time.Hour), 10*time.Hour), counted(scaled("web", "Scaled up replica set web-b from 1 to 2", 5*time.Minute), 3, 40*time.Minute)), 0,
			"11:55 deployment/prod/web scaled from 1 to 2 replicas\n11:20 deployment/prod/web scaled from 1 to 2 replicas",
			"deployment/prod/web 1 more scale event(s) with the text of another one: Scaled up replica set web-b from 1 to 2. When is not known, only that it was after 2026-10-01 11:20 UTC and not after 2026-10-01 11:55 UTC"},
		"an autoscaler": {[]runtime.Object{&autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: meta("web", 48*time.Hour), Spec: autoscalingv2.HorizontalPodAutoscalerSpec{ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{Kind: "Deployment", Name: "web"}}},
			counted(event("HorizontalPodAutoscaler", "web", "SuccessfulRescale", combined+"New size: 7; reason: cpu", 5*time.Minute), 6, 50*time.Minute)}, 0,
			"11:55 hpa/prod/web scaled deployment/web: New size: 7; reason: cpu", "hpa/prod/web 5" + lost + "2026-10-01 11:10 UTC and not after 2026-10-01 11:55 UTC"},
		"a node that was cordoned twice": {[]runtime.Object{&corev1.Node{ObjectMeta: meta("", 48*time.Hour)}, counted(event("Node", "node-1", "NodeNotSchedulable", "x", 5*time.Minute), 2, 40*time.Minute)}, 0,
			"11:55 node/node-1 cordoned, so no new pods go there\n11:20 node/node-1 cordoned, so no new pods go there", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := list(t, fake.NewSimpleClientset(tt.objs...), Options{Since: tt.since})
			check(t, lines(r), tt.want)
			check(t, undated(r), tt.more)
		})
	}
}

// With the strategy Recreate the old version goes to 0 before the new one is made.
func TestRecreate(t *testing.T) {
	const version2 = "11:30 deployment/prod/web new version, revision 2: image of app: web:1 to web:2"
	for name, tt := range map[string]struct {
		strategy appsv1.DeploymentStrategyType
		down     time.Duration // of revision 1
		from     string
		want     string
	}{
		"its scale-down":                 {appsv1.RecreateDeploymentStrategyType, 30*time.Minute + 20*time.Second, "1 to 0", version2},
		"to 0 by hand, long before":      {appsv1.RecreateDeploymentStrategyType, 34 * time.Minute, "1 to 0", version2 + "\n11:26 deployment/prod/web hint: the pods of one of its versions went to 0, and whether that is a rollout or the size of the Deployment is not known"},
		"not to 0":                       {appsv1.RecreateDeploymentStrategyType, 30*time.Minute + 20*time.Second, "3 to 1", version2 + "\n11:29 deployment/prod/web hint: the pods of one of its versions went to 1, and whether that is a rollout or the size of the Deployment is not known"},
		"to 0 by hand, another strategy": {appsv1.RollingUpdateDeploymentStrategyType, 30*time.Minute + 20*time.Second, "1 to 0", version2 + "\n11:29 deployment/prod/web hint: the pods of one of its versions went to 0, and whether that is a rollout or the size of the Deployment is not known"},
	} {
		t.Run(name, func(t *testing.T) {
			d := rolling("web", "NewReplicaSetAvailable", 29*time.Minute)
			d.Spec.Strategy.Type = tt.strategy
			d.CreationTimestamp = ago(38 * time.Minute)
			c := fake.NewSimpleClientset(d, replicaSet("web", "web-a", 1, 38*time.Minute, template("web:1")), replicaSet("web", "web-b", 2, 30*time.Minute, template("web:2")),
				scaled("web", "Scaled down replica set web-a from "+tt.from, tt.down), scaled("web", "Scaled up replica set web-b from 0 to 1", 30*time.Minute))
			r := list(t, c, Options{Since: 35 * time.Minute})
			check(t, lines(r), tt.want)
			if strings.Contains(fmt.Sprint(r.Changes), "revision 1") {
				t.Error("revision 1 was complete")
			}
		})
	}
}

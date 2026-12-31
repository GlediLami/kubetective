package changes

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
)

// The numbers of an event are those of one ReplicaSet. During a rollout they are not
// those of the Deployment.
func TestARolloutIsNoScaling(t *testing.T) {
	const old, now = "web-a", "web-b"
	up := func(name, numbers string, age time.Duration) *corev1.Event {
		return event("Deployment", "web", "ScalingReplicaSet", "Scaled up replica set "+name+" from "+numbers, age)
	}
	down := func(name, numbers string, age time.Duration) *corev1.Event {
		return event("Deployment", "web", "ScalingReplicaSet", "Scaled down replica set "+name+" from "+numbers, age)
	}
	since := func(reason string, age time.Duration) appsv1.DeploymentCondition {
		return appsv1.DeploymentCondition{Type: appsv1.DeploymentProgressing, Reason: reason, LastUpdateTime: ago(age)}
	}
	const version2 = "\n11:00 deployment/prod/web new version, revision 2: image of app: web:1 to web:2"
	for name, tt := range map[string]struct {
		began     time.Duration
		since     time.Duration
		condition *appsv1.DeploymentCondition
		left      int32 // pods of the old version now
		edits     []metav1.ManagedFieldsEntry
		events    []*corev1.Event
		want      string
	}{
		"it began before the window": {32 * time.Minute, 30 * time.Minute, nil, 0, nil, []*corev1.Event{up(now, "0 to 3", 32*time.Minute), down(old, "1 to 0", 29*time.Minute)},
			"11:31 deployment/prod/web the rollout of revision 2 still went on. It began at 2026-10-01 11:28 UTC"},
		"it is slow":                         {time.Hour, 0, nil, 0, nil, []*corev1.Event{up(now, "8 to 9", 44*time.Minute), down(old, "1 to 0", 42*time.Minute)}, version2},
		"it goes on":                         {time.Hour, 0, nil, 2, nil, []*corev1.Event{up(now, "8 to 9", 5*time.Minute)}, version2},
		"it goes on, as the Deployment says": {time.Hour, 0, ptr.To(since("ReplicaSetUpdated", 4*time.Minute)), 0, nil, []*corev1.Event{up(now, "8 to 9", 5*time.Minute)}, version2},
		"by hand during a rollout": {time.Hour, 0, ptr.To(since("ReplicaSetUpdated", 4*time.Minute)), 0, []metav1.ManagedFieldsEntry{edit("kubectl", "scale", 5*time.Minute)}, []*corev1.Event{up(now, "8 to 9", 5*time.Minute)},
			"11:55 deployment/prod/web hint: scaled through the API, and the numbers are not recorded (by kubectl)" + version2},
		"by hand after a rollout": {time.Hour, 0, ptr.To(since("NewReplicaSetAvailable", 55*time.Minute)), 0, []metav1.ManagedFieldsEntry{edit("kubectl", "scale", 52*time.Minute)}, []*corev1.Event{down(now, "9 to 0", 52*time.Minute), down(old, "1 to 0", 56*time.Minute)},
			"11:08 deployment/prod/web scaled from 9 to 0 replicas (by kubectl)" + version2},
		"by hand before a rollout": {time.Hour, 0, nil, 0, nil, []*corev1.Event{up(old, "3 to 5", 90*time.Minute), up(now, "0 to 2", time.Hour), down(old, "5 to 0", 59*time.Minute)},
			version2[1:] + "\n10:30 deployment/prod/web scaled from 3 to 5 replicas"},
		"of a version that was cleaned up": {time.Hour, 0, nil, 0, nil, []*corev1.Event{down("web-z", "1 to 0", 42*time.Minute)}, version2},
	} {
		t.Run(name, func(t *testing.T) {
			d := deployment("web", 48*time.Hour, tt.edits...)
			if tt.condition != nil {
				d.Status.Conditions = []appsv1.DeploymentCondition{*tt.condition}
			}
			before := replicaSet("web", old, 1, 48*time.Hour, template("web:1"))
			before.Spec.Replicas = &tt.left
			c := fake.NewSimpleClientset(d, before, replicaSet("web", now, 2, tt.began, template("web:2")))
			for _, e := range tt.events {
				if err := c.Tracker().Add(e); err != nil {
					t.Fatal(err)
				}
			}
			check(t, lines(list(t, c, Options{Since: tt.since})), tt.want)
		})
	}
}

// Without the ReplicaSets nobody knows what an event is about.
func TestScalingWithoutReplicaSets(t *testing.T) {
	c := fake.NewSimpleClientset(deployment("web", 48*time.Hour), event("Deployment", "web", "ScalingReplicaSet", "Scaled down replica set web-a from 1 to 0", 5*time.Minute))
	refuse(c, "replicasets", "")
	r := list(t, c, Options{})
	check(t, lines(r), "11:55 deployment/prod/web hint: the pods of one of its versions went to 0, and whether that is a rollout or the size of the Deployment is not known")
	if !slices.Contains(r.Unchecked, "replicasets") {
		t.Errorf("unchecked %v", r.Unchecked)
	}
	r.Changes, r.Total = nil, 0
	empty := list(t, fake.NewSimpleClientset(), Options{})
	for want, r := range map[string]*Result{"Not everything could be read": r, "That does not mean that nothing changed": empty} {
		var text, md bytes.Buffer
		r.Text(&text)
		r.Markdown(&md, func(s string) string { return s })
		if head, _, _ := strings.Cut(text.String(), "\n\n"); !strings.Contains(head, want) || !strings.Contains(md.String(), want) {
			t.Errorf("no %q above the list:\n%s", want, text.String())
		}
	}
}

func wrote(manager, fields string, age time.Duration) metav1.ManagedFieldsEntry {
	e := edit(manager, "", age)
	e.FieldsV1 = metav1.NewFieldsV1(fields)
	return e
}

// A wrong name blames somebody, so a manager needs proof.
func TestWhoMadeAVersion(t *testing.T) {
	const note = `{"f:metadata":{"f:annotations":{"f:downscaler/original-replicas":{}}}}`
	const spec = `{"f:spec":{"f:template":{"f:spec":{"f:containers":{}}}}}`
	const size = `{"f:spec":{"f:replicas":{}}}`
	at, later := time.Hour-5*time.Second, 5*time.Minute
	for name, tt := range map[string]struct {
		edits []metav1.ManagedFieldsEntry
		want  string
	}{
		"one owner of the template":          {[]metav1.ManagedFieldsEntry{wrote("helm", spec, at)}, "helm"},
		"next to a tool with an annotation":  {[]metav1.ManagedFieldsEntry{wrote("helm", spec, at), wrote("kube-downscaler", note, at)}, "helm"},
		"only a tool with an annotation":     {[]metav1.ManagedFieldsEntry{wrote("kube-downscaler", note, at)}, ""},
		"the owner wrote again later":        {[]metav1.ManagedFieldsEntry{wrote("kubectl-set", spec, later), wrote("kube-downscaler", note, at)}, ""},
		"another owner of the template":      {[]metav1.ManagedFieldsEntry{wrote("kubectl-set", spec, later), wrote("helm", spec, at)}, ""},
		"another owner, long before":         {[]metav1.ManagedFieldsEntry{wrote("kubectl-set", spec, 5*time.Hour), wrote("helm", spec, at)}, "helm"},
		"only the size":                      {[]metav1.ManagedFieldsEntry{wrote("keda", size, at)}, ""},
		"nothing says what the manager owns": {[]metav1.ManagedFieldsEntry{wrote("helm", "", at)}, ""},
	} {
		c := fake.NewSimpleClientset(deployment("web", 48*time.Hour, tt.edits...),
			replicaSet("web", "web-a", 1, 48*time.Hour, template("web:1")), replicaSet("web", "web-b", 2, time.Hour, template("web:2")))
		for _, x := range list(t, c, Options{}).Changes {
			if x.Kind == KindRollout && x.By != tt.want {
				t.Errorf("%s: by %q, want %q", name, x.By, tt.want)
			}
		}
	}
	made := &netv1.NetworkPolicy{ObjectMeta: meta("deny", time.Hour, wrote("stamper", note, time.Hour), wrote("kubectl-create", `{"f:spec":{"f:podSelector":{}}}`, later))}
	for _, x := range list(t, fake.NewSimpleClientset(made), Options{}).Changes {
		if x.Text == "created" && x.By != "" {
			t.Errorf("created by %q", x.By)
		}
	}
}

// kubectl scale leaves a manager without a time. Nobody may be named then, also not
// another manager that wrote at about that time.
func TestNoAuthorOfAScalingWithoutATime(t *testing.T) {
	const size = `{"f:spec":{"f:replicas":{}}}`
	timeless := wrote("kubectl", size, 0)
	timeless.Time, timeless.Subresource = nil, "scale"
	for name, tt := range map[string]struct {
		edits []metav1.ManagedFieldsEntry
		want  string
	}{
		"kubectl scale":                    {[]metav1.ManagedFieldsEntry{timeless}, ""},
		"next to another owner":            {[]metav1.ManagedFieldsEntry{timeless, wrote("helm", size, 5*time.Minute)}, ""},
		"a manager with a time":            {[]metav1.ManagedFieldsEntry{wrote("helm", size, 5*time.Minute)}, " (by helm)"},
		"a timeless one of something else": {[]metav1.ManagedFieldsEntry{{Manager: "x", FieldsV1: metav1.NewFieldsV1(`{"f:metadata":{}}`)}, wrote("helm", size, 5*time.Minute)}, " (by helm)"},
	} {
		c := fake.NewSimpleClientset(deployment("web", 48*time.Hour, tt.edits...), replicaSet("web", "web-a", 1, 48*time.Hour, template("web:1")),
			event("Deployment", "web", "ScalingReplicaSet", "Scaled up replica set web-a from 1 to 3", 5*time.Minute))
		t.Log(name)
		check(t, lines(list(t, c, Options{})), "11:55 deployment/prod/web scaled from 1 to 3 replicas"+tt.want)
	}
}

// What ran before a version has the next lower number, and not the next older age.
func TestWhatRanBefore(t *testing.T) {
	rs := func(name string, n int, age time.Duration) *appsv1.ReplicaSet {
		return replicaSet("web", "web-"+name, n, age, template("web:"+name))
	}
	for name, tt := range map[string]struct {
		sets []*appsv1.ReplicaSet
		want string
		back string
	}{
		"1, 2, back to 1, 3": {[]*appsv1.ReplicaSet{rs("a", 3, 48*time.Hour), rs("b", 2, 2*time.Hour), rs("c", 4, time.Hour)}, `
11:00 deployment/prod/web new version, revision 4: image of app: web:a to web:c
10:00 deployment/prod/web new version, revision 2: image of app: web:a to web:b`,
			"deployment/prod/web went back to an older version, then revision 3: image of app: web:b to web:a. When is not known, only that it was after 2026-10-01 10:00 UTC and not after 2026-10-01 11:00 UTC"},
		"the one before is gone": {[]*appsv1.ReplicaSet{rs("a", 3, 48*time.Hour), rs("c", 5, time.Hour)}, `
11:00 deployment/prod/web new version, revision 5, and the version before is gone, so what changed is not known`, ""},
		"back, and what ran before is gone": {[]*appsv1.ReplicaSet{rs("a", 6, 48*time.Hour), rs("b", 4, 90*time.Minute)}, `
10:30 deployment/prod/web new version, revision 4, and the version before is gone, so what changed is not known`,
			"deployment/prod/web went back to an older version, now revision 6, and the version before is gone, so what changed is not known. When is not known, only that it was after 2026-10-01 10:30 UTC"},
	} {
		c := fake.NewSimpleClientset(deployment("web", 48*time.Hour))
		for _, s := range tt.sets {
			if err := c.Tracker().Add(s); err != nil {
				t.Fatal(err)
			}
		}
		r := list(t, c, Options{})
		t.Log(name)
		check(t, lines(r), tt.want)
		check(t, undated(r), tt.back)
	}
}

// Templates of old versions are dropped while the list is read, but not the one that
// a new version is compared with.
func TestLongHistory(t *testing.T) {
	c := fake.NewSimpleClientset(deployment("web", 48*time.Hour), replicaSet("web", "web-new", 21, time.Hour, template("web:21")))
	for i := range 11 {
		n := 20 - i
		if err := c.Tracker().Add(replicaSet("web", fmt.Sprintf("web-%c", 'a'+i), n, 5*time.Hour+time.Duration(i)*time.Hour, template(fmt.Sprintf("web:%d", n)))); err != nil {
			t.Fatal(err)
		}
	}
	check(t, lines(list(t, c, Options{})), "11:00 deployment/prod/web new version, revision 21: image of app: web:20 to web:21")
}

func TestOnlyToolsAreNamedToOthers(t *testing.T) {
	r := &Result{}
	want := map[string]string{"": "", "kubectl-client-side-apply": "kubectl-client-side-apply", "argocd-controller": "argocd-controller", "helm": "helm",
		"alice": unnamed, "kubectl-alice": unnamed, "alice.smith@example.com": unnamed, "alice-controller": unnamed}
	for by := range want {
		r.Changes = append(r.Changes, Change{Object: by, By: by})
	}
	for _, c := range r.Shared().Changes {
		if c.By != want[c.Object] {
			t.Errorf("%q is shown as %q", c.Object, c.By)
		}
	}
	for _, c := range r.Changes {
		if c.By != c.Object {
			t.Error("the list for the terminal has changed")
		}
	}
}

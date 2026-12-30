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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/alertgroup"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/together"
)

// A full disk makes calls fail too. The line about the disk decides, and a call that
// failed after it does not take its place without a reason.
func TestFullDiskAndFailedCalls(t *testing.T) {
	const full, call = "Error: write /data/db: no space left on device", "Error: connect ECONNREFUSED 10.0.0.5:5432"
	for name, tc := range map[string]struct {
		log  string
		full bool
	}{
		"the call came first":          {call + "\n" + full, true},
		"both in one line":             {"connection to db:5432 failed: could not write /data/x: No space left on device", true},
		"without the word error":       {call + "\n" + "write /data/db: no space left on device", true},
		"only the call":                {call, false},
		"the call came after the disk": {full + "\n" + call, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := notReady("store", nil)
			w.spec = store("app:1").spec
			res := said(t, append(storage(), w.objects()...), map[string]string{"prod/app": tc.log}, "deployment", "store")
			var disk, calls bool
			for _, h := range res.Hypotheses {
				disk, calls = disk || strings.HasPrefix(h.ID, "diskfull."), calls || strings.HasPrefix(h.ID, "unreached.")
			}
			top := topHypothesis(res)
			if tc.full && (top == nil || !strings.HasPrefix(top.ID, "diskfull.") || calls) || !tc.full && (top == nil || strings.HasPrefix(top.ID, "diskfull.")) {
				t.Errorf("disk %t, calls %t, top %+v", disk, calls, top)
			}
		})
	}
}

// A run that crashes over a full disk is a full disk. That the next runs are skipped
// follows from it.
func TestFullDiskAndARunThatDoesNotEnd(t *testing.T) {
	skipped := cronEvent("JobAlreadyActive", "Not starting job because prior execution is running and concurrency policy is Forbid", 4, 9*time.Minute, time.Minute)
	log := map[string]string{"prod/app": "write /data/settle.db: no space left on device"}
	crashes := func(p *corev1.Pod) {
		p.Status = crashing("x").status
	}
	res := said(t, cronRuns(batchv1.ForbidConcurrent, 10*time.Minute, crashes, skipped), log, "cronjob", "settle")
	if top := topHypothesis(res); top == nil || !strings.HasPrefix(top.ID, "diskfull.") {
		t.Errorf("crashing: %+v", top)
	}
	// The pod runs and is ready, so the line is what the claim quotes and no verdict.
	res = said(t, cronRuns(batchv1.ForbidConcurrent, 10*time.Minute, func(*corev1.Pod) {}, skipped), log, "cronjob", "settle")
	wantClaim(t, res, model.CatJob, "job/settle-1 still runs since")
	wantClaim(t, res, model.CatJob, "no space left on device")
}

// A default limit for ephemeral storage explains an eviction and no full volume.
func TestFullDiskAndALimitFromOutside(t *testing.T) {
	limited := func(p *corev1.Pod) {
		p.Annotations[limitRanger] = "LimitRanger plugin set: ephemeral-storage limit for container app"
		p.Spec.Containers[0].Resources.Limits = amount(corev1.ResourceEphemeralStorage, "50Mi")
	}
	range50 := limitRange("small", amount(corev1.ResourceEphemeralStorage, "50Mi"))
	for name, tc := range map[string]struct{ log, claim string }{
		"a claim":  {"write /data/a: no space left on device", "The volume of PersistentVolumeClaim store-data"},
		"the node": {"open /var/log/app.log: no space left on device", "The disk of node node-a is full"},
	} {
		t.Run(name, func(t *testing.T) {
			res := said(t, append(append(adds(store("app:1"), limited), storage()...), range50), map[string]string{"prod/app": tc.log}, "deployment", "store")
			wantTop(t, res, model.CatStorage, tc.claim)
			if res.Who.Side == model.SideSetup || strings.Contains(topAction(res), "limitrange") || strings.Contains(res.Who.Reason, "ephemeral") {
				t.Errorf("who %+v, next %s", res.Who, topAction(res))
			}
		})
	}
	w := healthy("api")
	w.status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: `Container app exceeded its local ephemeral storage limit "50Mi". `}
	res := said(t, append(adds(w, limited), range50), nil, "deployment", "api")
	wantTop(t, res, model.CatStorage, "more ephemeral storage than its limit and was evicted, set by LimitRange small and not by the workload")
	wantWho(t, res.Who, model.SideSetup, "LimitRange small")
	wantNext(t, res, "limitrange/small", "deployment/api")
}

func waitsForVolume(name string, provisioner string) []runtime.Object {
	objs := append(waitingForAVolume(), claimFor(provisioner, false)...)
	for _, o := range objs {
		switch o := o.(type) {
		case *appsv1.Deployment:
			o.Name = strings.ReplaceAll(o.Name, "docs", name)
		case *appsv1.ReplicaSet:
			o.Name, o.OwnerReferences[0].Name = strings.ReplaceAll(o.Name, "docs", name), name
		case *corev1.Pod:
			o.Name, o.OwnerReferences[0].Name = strings.ReplaceAll(o.Name, "docs", name), strings.ReplaceAll(o.OwnerReferences[0].Name, "docs", name)
			o.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = name
		case *corev1.Service, *corev1.Endpoints:
			o.(metav1.Object).SetName(name)
		case *corev1.PersistentVolumeClaim:
			o.Name = name
		}
	}
	return objs
}

// Claims that wait for one provisioner have one cause, in a scan and for a group of alerts.
func TestProvisionerDownIsOneCause(t *testing.T) {
	cluster := func(available int32) *fake.Clientset {
		objs := append(waitsForVolume("docs", "rancher.io/local-path"), waitsForVolume("wiki", "rancher.io/local-path")...)
		return answerLogs(fake.NewSimpleClientset(append(objs, operator("local-path-storage", "local-path-provisioner", 1, available))...))
	}
	const name = "deployment/local-path-storage/local-path-provisioner"
	r, text := scanOf(t, cluster(0), nil)
	if len(r.Groups) != 1 || r.Groups[0].ID != "provisioner/"+name || len(r.Groups[0].Workloads) != 2 || r.Groups[0].Who.Side != model.SidePlatform || !strings.Contains(r.Groups[0].Next, "kubetective investigate deployment/local-path-provisioner -n local-path-storage") {
		t.Errorf("scan:\n%s", text)
	}
	// One that runs can refuse each of them for its own reason.
	if r, text := scanOf(t, cluster(1), nil); len(r.Groups) != 0 {
		t.Errorf("it runs:\n%s", text)
	}

	p, err := alert.Parse(alert.Alertmanager, []byte(fmt.Sprintf(`{"alerts":[%s,%s]}`, podAlert("docs"), podAlert("wiki"))))
	if err != nil {
		t.Fatal(err)
	}
	ans, err := alertgroup.Run(context.Background(), p, alertgroup.Options{Investigate: answers(cluster(0))})
	if err != nil {
		t.Fatal(err)
	}
	if g := ans.Group; len(g.Causes) != 1 || g.Causes[0].Kind != together.Provisioner {
		t.Errorf("alerts: %+v", g)
	}
}

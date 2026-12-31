package scan

import (
	"context"
	"fmt"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/collect"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
)

// deadPod is a pod in phase Failed. It never runs again, so only its controller
// knows whether something is missing.
type deadPod struct {
	name, reason string
	old          bool
	at           time.Time
	born         time.Time
	stopped      time.Time
	owner        metav1.OwnerReference
	fact         podFact
	node         string        // that ended it, "" when something else did
	repeats      bool          // it can be one of a loop
	ran          time.Duration // from its creation to its end
	revision     string        // of its workload
	overLimit    string        // the text of the kubelet when it was a limit of the pod
}

func deadPodOf(p *corev1.Pod, w model.ResourceRef, reason string, old bool) deadPod {
	d := deadPod{fact: factOf(p, w), name: p.Name, reason: reason, old: old, at: k8scollect.FailedAt(p), born: p.CreationTimestamp.Time, stopped: k8scollect.StoppedAt(p), repeats: k8scollect.CanRepeat(p), revision: k8scollect.RevisionHash(p)}
	d.ran = d.at.Sub(p.CreationTimestamp.Time)
	if k8scollect.EndedByNode(p) {
		d.node = p.Spec.NodeName
	}
	if p.Status.Reason == k8scollect.ReasonEvicted && analyze.EvictedByOwnLimit(p.Status.Message) {
		d.overLimit = p.Status.Message
	}
	if len(p.OwnerReferences) > 0 {
		d.owner = p.OwnerReferences[0]
	}
	return d
}

// ownLoop is the sentence about a workload that failed by its own limit again and again
// before something else, such as a dead node, stopped it.
func ownLoop(w model.ResourceRef, pods []deadPod, now time.Time) string {
	var fails []analyze.Fail
	message := ""
	for _, d := range pods {
		if d.overLimit == "" {
			continue
		}
		if message == "" {
			message = d.overLimit
		}
		fails = append(fails, analyze.Fail{Born: now.Sub(d.born), Stopped: now.Sub(d.stopped), Ago: now.Sub(d.at)})
	}
	return analyze.OwnLoop(w.String(), fails, message)
}

type fate int

const (
	stillMissing fate = iota // or nobody can say
	replaced                 // its work is done, or another pod does it
	over                     // nobody wants another pod
	triesAgain
	inVain // its Job still runs, and cannot succeed or gets nowhere
)

// controllers answers what became of the work of a dead pod. It lists a kind only
// when a dead pod asks for it.
type controllers struct {
	ctx    context.Context
	client kubernetes.Interface
	ns     string
	tries  jobTries
	live   map[string]bool // workloads with a pod that did not end
}

// jobTries are the pods of each Job, by namespace and name.
type jobTries map[string]analyze.Tries

func (j jobTries) see(p *corev1.Pod, now time.Time) {
	if len(p.OwnerReferences) == 0 || p.OwnerReferences[0].Kind != "Job" {
		return
	}
	k := p.Namespace + "/" + p.OwnerReferences[0].Name
	t := j[k]
	end := k8scollect.FailedAt(p)
	switch p.Status.Phase {
	case corev1.PodFailed:
		t.Failed = append(t.Failed, analyze.Try{Ago: now.Sub(end), Ran: end.Sub(p.CreationTimestamp.Time)})
	case corev1.PodSucceeded:
		t.Succeeded = append(t.Succeeded, now.Sub(end))
	case corev1.PodRunning:
		t.Running = append(t.Running, now.Sub(p.CreationTimestamp.Time))
	}
	j[k] = t
}

func (c controllers) fate(w model.ResourceRef, d deadPod) fate {
	if d.owner.Kind == "Job" {
		return c.jobFate(w, d)
	}
	ready, done := false, false
	switch w.Kind {
	case "deployment":
		list, err := collect.List(c.ctx, "deployments/"+c.ns, func() (*appsv1.DeploymentList, error) {
			return c.client.AppsV1().Deployments(c.ns).List(c.ctx, metav1.ListOptions{})
		})
		if err == nil {
			o := find(list.Items, w.Namespace, w.Name)
			ready = o != nil && k8scollect.DeploymentReady(o)
			done = o != nil && k8scollect.NoneWanted(o) || o == nil && c.withoutOwner(w, d)
		}
	case "replicaset":
		list, err := collect.List(c.ctx, "replicasets/"+c.ns, func() (*appsv1.ReplicaSetList, error) {
			return c.client.AppsV1().ReplicaSets(c.ns).List(c.ctx, metav1.ListOptions{})
		})
		if err == nil {
			o := find(list.Items, w.Namespace, w.Name)
			ready, done = o != nil && k8scollect.ReplicaSetReady(o), wantsNone(c, w, o, d)
		}
	case "statefulset":
		list, err := collect.List(c.ctx, "statefulsets/"+c.ns, func() (*appsv1.StatefulSetList, error) {
			return c.client.AppsV1().StatefulSets(c.ns).List(c.ctx, metav1.ListOptions{})
		})
		if err == nil {
			o := find(list.Items, w.Namespace, w.Name)
			ready, done = o != nil && k8scollect.StatefulSetReady(o), wantsNone(c, w, o, d)
		}
	case "daemonset":
		list, err := collect.List(c.ctx, "daemonsets/"+c.ns, func() (*appsv1.DaemonSetList, error) {
			return c.client.AppsV1().DaemonSets(c.ns).List(c.ctx, metav1.ListOptions{})
		})
		if err == nil {
			o := find(list.Items, w.Namespace, w.Name)
			ready, done = o != nil && k8scollect.DaemonSetReady(o), wantsNone(c, w, o, d)
		}
	}
	switch {
	case done:
		return over
	case ready:
		return replaced
	}
	return stillMissing
}

// wantsNone reports that the owner of a failed pod makes no other one: it is at 0, it was
// deleted, or a new one has its name. A workload that still has a live pod is not gone, whatever the list says.
func wantsNone[T any, P interface {
	*T
	metav1.Object
}](c controllers, w model.ResourceRef, o P, d deadPod) bool {
	if o == nil {
		return !c.live[w.String()]
	}
	return !sameUID(o.GetUID(), d.owner.UID) || k8scollect.NoneWanted(o)
}

// withoutOwner reports a pod of a Deployment that is not there. Its ReplicaSet can live on,
// or belong to something else that makes ReplicaSets, such as a Rollout.
func (c controllers) withoutOwner(w model.ResourceRef, d deadPod) bool {
	list, err := collect.List(c.ctx, "replicasets/"+c.ns, func() (*appsv1.ReplicaSetList, error) {
		return c.client.AppsV1().ReplicaSets(c.ns).List(c.ctx, metav1.ListOptions{})
	})
	if err != nil {
		return false
	}
	o := find(list.Items, w.Namespace, d.owner.Name)
	return wantsNone(c, w, o, d)
}

// keepsFailing reports a workload that is ready and loses one pod after the other.
// These pods come back.
func keepsFailing(g *group, replacedPods []deadPod, now time.Time) (pods []deadPod, l analyze.Loss) {
	var fails []analyze.Fail
	for _, d := range replacedPods {
		if d.repeats && d.owner.Kind != "Job" && analyze.CurrentRevision(d.revision, g.revisions) {
			pods, fails = append(pods, d), append(fails, analyze.Fail{Born: now.Sub(d.born), Stopped: now.Sub(d.stopped), Ago: now.Sub(d.at)})
		}
	}
	l, yes := analyze.KeepsFailing(fails)
	if !yes {
		return nil, l
	}
	return slices.DeleteFunc(pods, func(d deadPod) bool { return !l.Counts(now.Sub(d.at)) }), l
}

func (c controllers) jobFate(w model.ResourceRef, d deadPod) fate {
	list, err := collect.List(c.ctx, "jobs/"+c.ns, func() (*batchv1.JobList, error) {
		return c.client.BatchV1().Jobs(c.ns).List(c.ctx, metav1.ListOptions{})
	})
	if err != nil {
		return stillMissing
	}
	j := find(list.Items, w.Namespace, d.owner.Name)
	if j == nil || !sameUID(j.UID, d.owner.UID) || k8scollect.JobDone(j) {
		return replaced // without its Job, nothing waits for the work any more
	}
	for i := range list.Items {
		// A failure before a success is over.
		if o := &list.Items[i]; w.Kind == "cronjob" && k8scollect.JobDone(o) && jobOwner(o) == w && j.CreationTimestamp.Before(&o.CreationTimestamp) {
			return replaced
		}
	}
	if k8scollect.NoneWanted(j) {
		return over
	}
	if k8scollect.JobTrying(j) {
		t := c.tries[j.Namespace+"/"+j.Name]
		t.Count, t.Worked = int64(j.Status.Failed), int64(j.Status.Succeeded)
		if t.InVain() {
			return inVain
		}
		return triesAgain
	}
	if j.Status.Active > 0 && k8scollect.JobFailure(j) == nil {
		return inVain // one of its indexes has no tries left, however long that is ago
	}
	return stillMissing
}

func sameUID(a, b types.UID) bool { return a == "" || b == "" || a == b }

func find[T any, P interface {
	*T
	metav1.Object
}](items []T, ns, name string) P {
	for i := range items {
		if o := P(&items[i]); o.GetNamespace() == ns && o.GetName() == name {
			return o
		}
	}
	return nil
}

func earlyJob(w model.ResourceRef, d deadPod, now time.Time) Item {
	it := early(TypeWorkload, w, d.at, fmt.Sprintf("%s. Pod %s failed (%s), and the Job still has tries left", began("began to fail", d.at, now), d.name, d.reason))
	it.pod = model.ResourceRef{Kind: "pod", Namespace: w.Namespace, Name: d.name}
	return it
}

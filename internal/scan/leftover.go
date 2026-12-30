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
	owner        metav1.OwnerReference
	fact         podFact
	node         string // that ended it, "" when its own container did
}

func deadPodOf(p *corev1.Pod, w model.ResourceRef, reason string, old bool) deadPod {
	d := deadPod{name: p.Name, reason: reason, old: old, at: failedAt(p), fact: factOf(p, w)}
	if p.Status.Reason != "" || disrupted(p) {
		d.node = p.Spec.NodeName
	}
	if len(p.OwnerReferences) > 0 {
		d.owner = p.OwnerReferences[0]
	}
	return d
}

// disrupted reports a pod that the cluster ended, such as one whose node is gone.
func disrupted(p *corev1.Pod) bool {
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.DisruptionTarget && c.Status == corev1.ConditionTrue
	})
}

type fate int

const (
	stillMissing fate = iota // or nobody can say
	replaced                 // its work is done, or another pod does it
	triesAgain
)

// controllers answers what became of the work of a dead pod. It lists a kind only
// when a dead pod asks for it.
type controllers struct {
	ctx    context.Context
	client kubernetes.Interface
	ns     string
}

func (c controllers) fate(w model.ResourceRef, d deadPod) fate {
	if d.owner.Kind == "Job" {
		return c.jobFate(w, d)
	}
	ready := false
	switch w.Kind {
	case "deployment":
		list, err := collect.List(c.ctx, "deployments/"+c.ns, func() (*appsv1.DeploymentList, error) {
			return c.client.AppsV1().Deployments(c.ns).List(c.ctx, metav1.ListOptions{})
		})
		if err == nil {
			o := find(list.Items, w.Namespace, w.Name)
			ready = o != nil && k8scollect.DeploymentReady(o)
		}
	case "replicaset":
		list, err := collect.List(c.ctx, "replicasets/"+c.ns, func() (*appsv1.ReplicaSetList, error) {
			return c.client.AppsV1().ReplicaSets(c.ns).List(c.ctx, metav1.ListOptions{})
		})
		if err == nil {
			o := find(list.Items, w.Namespace, w.Name)
			ready = o != nil && k8scollect.ReplicaSetReady(o)
		}
	case "statefulset":
		list, err := collect.List(c.ctx, "statefulsets/"+c.ns, func() (*appsv1.StatefulSetList, error) {
			return c.client.AppsV1().StatefulSets(c.ns).List(c.ctx, metav1.ListOptions{})
		})
		if err == nil {
			o := find(list.Items, w.Namespace, w.Name)
			ready = o != nil && k8scollect.StatefulSetReady(o)
		}
	case "daemonset":
		list, err := collect.List(c.ctx, "daemonsets/"+c.ns, func() (*appsv1.DaemonSetList, error) {
			return c.client.AppsV1().DaemonSets(c.ns).List(c.ctx, metav1.ListOptions{})
		})
		if err == nil {
			o := find(list.Items, w.Namespace, w.Name)
			ready = o != nil && k8scollect.DaemonSetReady(o)
		}
	}
	if ready {
		return replaced
	}
	return stillMissing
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
	if k8scollect.JobTrying(j) {
		return triesAgain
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

package scan

import (
	"context"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/pager"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/analyze/certificate"
	"github.com/GlediLami/kubetective/internal/analyze/route"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
)

// jobOwner is the CronJob that made a Job, or the Job itself.
func jobOwner(j *batchv1.Job) model.ResourceRef {
	if len(j.OwnerReferences) > 0 && j.OwnerReferences[0].Kind == "CronJob" {
		return model.ResourceRef{Kind: "cronjob", Namespace: j.Namespace, Name: j.OwnerReferences[0].Name}
	}
	return model.ResourceRef{Kind: "job", Namespace: j.Namespace, Name: j.Name}
}

// objectMeta says who made a workload.
type objectMeta struct {
	labels, annotations map[string]string
	owner               objectID
}

// withoutPods finds broken things that no pod shows: workloads that cannot
// create pods, load balancers without an address, failed Jobs whose pods are
// gone, Jobs that their queue never admits, and namespaces that do not finish deleting.
// young are those that may still come up. A kind that cannot be listed is named in
// unchecked.
func withoutPods(ctx context.Context, client kubernetes.Interface, opt Options, have []Item) (found, young []Item, unchecked []string, made map[string]objectMeta, err error) {
	known := map[string]bool{}
	for _, it := range have {
		known[it.Target.String()] = true
	}
	var out []Item
	add := func(target model.ResourceRef, symptom string, probe model.ResourceRef) {
		if known[target.String()] {
			return
		}
		known[target.String()] = true
		out = append(out, Item{Type: TypeWorkload, Target: target, Symptom: symptom, pod: probe})
	}
	wait := func(target model.ResourceRef, since metav1.Time, what string) {
		young = append(young, early(TypeWorkload, target, since.Time, began("began to start", since.Time, opt.Now)+". "+what))
	}
	meta := map[string]objectMeta{}
	// note keeps what says who manages a broken workload.
	note := func(ref model.ResourceRef, o metav1.Object) {
		if ref.Kind != "job" {
			opt.seen.workload(ref, o)
		}
		if !known[ref.String()] {
			return
		}
		m := objectMeta{labels: o.GetLabels(), annotations: o.GetAnnotations()}
		if own := metav1.GetControllerOf(o); own != nil {
			gv, _ := schema.ParseGroupVersion(own.APIVersion)
			m.owner = objectID{gv.Group, own.Kind, o.GetNamespace(), own.Name}
		}
		meta[ref.String()] = m
	}
	old := func(t metav1.Time) bool { return opt.Now.Sub(t.Time) > analyze.StartupGrace*time.Second }

	ns := opt.Namespace
	var budgets []policyv1.PodDisruptionBudget
	jobs := map[string][]*batchv1.Job{} // finished Jobs by the workload that owns them
	var queued []*batchv1.Job           // suspended Jobs that wait for Kueue
	checks := []struct {
		kind string
		list func(context.Context, metav1.ListOptions) (runtime.Object, error)
		see  func(runtime.Object)
	}{
		{"deployments", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			return client.AppsV1().Deployments(ns).List(ctx, o)
		}, func(obj runtime.Object) {
			d := obj.(*appsv1.Deployment)
			ref := model.ResourceRef{Kind: "deployment", Namespace: d.Namespace, Name: d.Name}
			if k8scollect.PodsBlocked(d) {
				add(ref, "pods cannot be created", ref)
			} else if (d.Spec.Replicas == nil || *d.Spec.Replicas > 0) && d.Status.Replicas == 0 {
				if old(d.CreationTimestamp) {
					add(ref, "no pods", ref)
				} else {
					wait(ref, d.CreationTimestamp, "It has no pods yet")
				}
			}
			note(ref, d)
		}},
		{"statefulsets", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			return client.AppsV1().StatefulSets(ns).List(ctx, o)
		}, func(obj runtime.Object) {
			s := obj.(*appsv1.StatefulSet)
			ref := model.ResourceRef{Kind: "statefulset", Namespace: s.Namespace, Name: s.Name}
			if (s.Spec.Replicas == nil || *s.Spec.Replicas > 0) && s.Status.Replicas == 0 {
				if old(s.CreationTimestamp) {
					add(ref, "no pods", ref)
				} else {
					wait(ref, s.CreationTimestamp, "It has no pods yet")
				}
			}
			note(ref, s)
		}},
		{"daemonsets", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			return client.AppsV1().DaemonSets(ns).List(ctx, o)
		}, func(obj runtime.Object) {
			d := obj.(*appsv1.DaemonSet)
			ref := model.ResourceRef{Kind: "daemonset", Namespace: d.Namespace, Name: d.Name}
			if d.Status.DesiredNumberScheduled > 0 && d.Status.CurrentNumberScheduled == 0 {
				if old(d.CreationTimestamp) {
					add(ref, "no pods", ref)
				} else {
					wait(ref, d.CreationTimestamp, "It has no pods yet")
				}
			}
			note(ref, d)
		}},
		{"services", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			return client.CoreV1().Services(ns).List(ctx, o)
		}, func(obj runtime.Object) {
			s := obj.(*corev1.Service)
			ref := model.ResourceRef{Kind: "service", Namespace: s.Namespace, Name: s.Name}
			if k8scollect.LoadBalancerPending(s, opt.Now) {
				add(ref, "no external address", ref)
			} else if k8scollect.LoadBalancerPending(s, opt.Now.Add(k8scollect.StuckAfter)) {
				wait(ref, s.CreationTimestamp, "It has no external address yet")
			}
		}},
		{"horizontalpodautoscalers", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			return client.AutoscalingV2().HorizontalPodAutoscalers(ns).List(ctx, o)
		}, func(obj runtime.Object) {
			h := obj.(*autoscalingv2.HorizontalPodAutoscaler)
			ref := model.ResourceRef{Kind: strings.ToLower(h.Spec.ScaleTargetRef.Kind), Namespace: h.Namespace, Name: h.Spec.ScaleTargetRef.Name}
			hpa := model.ResourceRef{Kind: "hpa", Namespace: h.Namespace, Name: h.Name}
			switch lost, _ := k8scollect.FindLostTarget(ctx, client, h, opt.Now); {
			case lost == nil:
			case lost.Problem == k8scollect.TargetJustMade:
				young = append(young, early(TypeWorkload, hpa, lost.Made, began("its target "+ref.String()+" was made", lost.Made, opt.Now)+". The autoscaler has not looked at it since"))
				return
			default: // the investigation says what is wrong with it
				add(hpa, "it cannot find its target", hpa)
				return
			}
			switch ref.Kind {
			case "deployment", "statefulset":
				if k8scollect.HPAProblem(h, opt.Now) != nil {
					add(ref, "autoscaling does not work", ref)
				} else if c := k8scollect.HPAProblem(h, opt.Now.Add(k8scollect.HPAGrace)); c != nil {
					hpa := model.ResourceRef{Kind: "horizontalpodautoscaler", Namespace: h.Namespace, Name: h.Name}
					it := early(TypeWorkload, hpa, c.LastTransitionTime.Time, began("began to fail", c.LastTransitionTime.Time, opt.Now)+". It cannot scale "+ref.String()+" ("+c.Reason+")")
					it.pod = ref
					young = append(young, it)
				}
			}
		}},
		{"poddisruptionbudgets", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			return client.PolicyV1().PodDisruptionBudgets(ns).List(ctx, o)
		}, func(obj runtime.Object) {
			budgets = append(budgets, *obj.(*policyv1.PodDisruptionBudget))
		}},
		{"jobs", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			return client.BatchV1().Jobs(ns).List(ctx, o)
		}, func(obj runtime.Object) {
			j := obj.(*batchv1.Job)
			note(model.ResourceRef{Kind: "job", Namespace: j.Namespace, Name: j.Name}, j)
			if k8scollect.InQueue(j) && old(j.CreationTimestamp) {
				queued = append(queued, j)
			}
			if k8scollect.JobFailure(j) == nil && j.Status.Succeeded == 0 {
				return
			}
			owner := jobOwner(j)
			jobs[owner.String()] = append(jobs[owner.String()], j)
		}},
		{"namespaces", func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
			if ns == "" {
				return k8scollect.AllNamespaces(ctx, client)
			}
			one, err := client.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			if err != nil {
				return nil, err
			}
			return &corev1.NamespaceList{Items: []corev1.Namespace{*one}}, nil
		}, func(obj runtime.Object) {
			n := obj.(*corev1.Namespace)
			if k8scollect.NamespaceStuck(n, opt.Now) {
				ref := model.ResourceRef{Kind: "namespace", Name: n.Name}
				add(ref, "Terminating", ref)
			}
		}},
	}
	for _, c := range checks {
		p := pager.New(c.list)
		p.PageSize = pageSize
		err := p.EachListItem(ctx, metav1.ListOptions{}, func(obj runtime.Object) error { c.see(obj); return nil })
		if ctx.Err() != nil {
			return nil, nil, nil, nil, ctx.Err()
		}
		if err != nil {
			unchecked = append(unchecked, c.kind)
		}
	}
	never, unread := k8scollect.NeverAdmitted(ctx, opt.Dynamic, ns, queued)
	if unread != "" {
		unchecked = append(unchecked, unread)
	}
	for _, j := range never {
		add(jobOwner(j), "never admitted by its queue", model.ResourceRef{Kind: "job", Namespace: j.Namespace, Name: j.Name})
	}
	drains, notRead := k8scollect.DrainBlocked(ctx, client, budgets, opt.Now)
	unchecked = append(unchecked, notRead...)
	for _, d := range drains {
		w, probe := k8scollect.WorkloadOf(d.Pod), model.ResourceRef{Kind: "pod", Namespace: d.Pod.Namespace, Name: d.Pod.Name}
		if d.Young.IsZero() {
			add(w, "blocks the drain of node "+d.Pod.Spec.NodeName, probe)
			continue
		}
		it := earlyBudget(w, d, opt.Now)
		it.pod = probe
		young = append(young, it)
	}
	routes, missed := k8scollect.Routes(ctx, client, opt.Dynamic, ns, opt.Now)
	if ctx.Err() != nil {
		return nil, nil, nil, nil, ctx.Err()
	}
	unchecked = append(unchecked, missed...)
	for _, o := range routes {
		if ps := route.Problems(o); len(ps) > 0 {
			add(o.Resource, analyze.Short(ps[0].Text, 80), o.Resource)
		}
		// A certificate is investigated through the route that uses it.
		if via, _ := o.Payload["via"].(string); via != "" {
			expired, notIssued := certificate.Broken(o)
			ref := model.ResourceRef{Kind: strings.SplitN(via, "/", 2)[0], Namespace: o.Resource.Namespace, Name: strings.SplitN(via, "/", 2)[1]}
			if expired {
				add(ref, "TLS certificate expired", ref)
			} else if notIssued {
				add(ref, "TLS certificate not issued", ref)
			}
		}
	}
	for _, runs := range jobs {
		// A failure before a success is over.
		sort.Slice(runs, func(i, j int) bool { return runs[j].CreationTimestamp.Before(&runs[i].CreationTimestamp) })
		last := runs[0]
		cond := k8scollect.JobFailure(last)
		if cond == nil || opt.Now.Sub(cond.LastTransitionTime.Time) > opt.Since {
			continue
		}
		add(jobOwner(last), "Job failed: "+cond.Reason, model.ResourceRef{Kind: "job", Namespace: last.Namespace, Name: last.Name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Target.String() < out[j].Target.String() })
	return out, young, unchecked, meta, nil
}

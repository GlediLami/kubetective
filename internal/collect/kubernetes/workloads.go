package kubernetes

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

const (
	// StuckAfter is how long a deletion may run past its deadline, and how long
	// a load balancer may take, before it counts as stuck.
	StuckAfter = 2 * time.Minute
	// maxJobRuns bounds how many runs of a CronJob are investigated.
	maxJobRuns = 3
)

// collectJob investigates a Job through its pods.
func (c *run) collectJob(ctx context.Context, scope *collect.ScopePlan, ns, name string) ([]model.Observation, []model.SourceRef, error) {
	job, err := c.client.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("get job %s/%s: %w", ns, name, err)
	}
	refs := []model.SourceRef{jobRef(ns, name)}
	obs := c.jobObservations(ctx, ns, name, scope.Window)
	pods, err := c.podsInNamespace(ctx, ns)
	if err != nil {
		return obs, refs, fmt.Errorf("list pods in namespace %s: %w", ns, err)
	}
	for i := range pods {
		if !ownedBy(pods[i].OwnerReferences, "Job", job.UID) {
			continue
		}
		if o, r, perr := c.collectPod(ctx, scope, ns, pods[i].Name); perr == nil {
			obs, refs = append(obs, o...), append(refs, r...)
		}
	}
	return obs, refs, nil
}

func jobRef(ns, name string) model.SourceRef {
	return model.SourceRef{System: "k8s", Query: fmt.Sprintf("GET /apis/batch/v1/namespaces/%s/jobs/%s", ns, name)}
}

// jobObservations reads a Job and its events once per collection.
func (c *run) jobObservations(ctx context.Context, ns, name string, w api.Window) []model.Observation {
	key := ns + "/" + name
	if o, ok := c.jobs[key]; ok {
		return o
	}
	c.jobs[key] = nil
	job, err := c.client.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil // no permission, or deleted: the pods still speak
	}
	out := []model.Observation{jobStateObservation(job, c.now)}
	if evs, err := c.eventsFor(ctx, ns, "Job", name, w); err == nil {
		out = append(out, evs...)
	}
	c.jobs[key] = out
	return out
}

// JobFailure returns the condition that ended a Job in failure, or nil.
func JobFailure(job *batchv1.Job) *batchv1.JobCondition {
	for i := range job.Status.Conditions {
		if cond := &job.Status.Conditions[i]; cond.Type == batchv1.JobFailed && cond.Status == corev1.ConditionTrue {
			return cond
		}
	}
	return nil
}

func jobStateObservation(job *batchv1.Job, now time.Time) model.Observation {
	desired := int32(1)
	if job.Spec.Parallelism != nil {
		desired = *job.Spec.Parallelism
	}
	limit := int32(6) // the API default
	if job.Spec.BackoffLimit != nil {
		limit = *job.Spec.BackoffLimit
	}
	payload := map[string]any{
		"active": job.Status.Active, "succeeded": job.Status.Succeeded, "failed": job.Status.Failed,
		"backoff_limit": limit, "desired_replicas": desired, "failed_condition": false,
		"suspended":   job.Spec.Suspend != nil && *job.Spec.Suspend,
		"age_seconds": secondsSince(job.CreationTimestamp.Time, now),
	}
	ts := job.CreationTimestamp.Time
	if cond := JobFailure(job); cond != nil {
		payload["failed_condition"], payload["reason"], payload["message"] = true, cond.Reason, cond.Message
		if !cond.LastTransitionTime.IsZero() {
			ts = cond.LastTransitionTime.Time
		}
	}
	return collect.NewObservation("job.state", jobRef(job.Namespace, job.Name), ts,
		model.ResourceRef{Kind: "job", Namespace: job.Namespace, Name: job.Name}, payload, 1.0)
}

// collectCronJob investigates the newest runs of a CronJob, stopping at the
// last one that succeeded: a failure before a success is over.
func (c *run) collectCronJob(ctx context.Context, scope *collect.ScopePlan, ns, name string) ([]model.Observation, []model.SourceRef, error) {
	cj, err := c.client.BatchV1().CronJobs(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("get cronjob %s/%s: %w", ns, name, err)
	}
	refs := []model.SourceRef{{System: "k8s", Query: fmt.Sprintf("GET /apis/batch/v1/namespaces/%s/cronjobs/%s", ns, name)}}
	obs, err := c.eventsFor(ctx, ns, "CronJob", name, scope.Window)
	if err != nil {
		refs = append(refs, model.SourceRef{System: "k8s", Query: "list events", RawRef: err.Error()})
	}
	list, err := c.client.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return obs, refs, fmt.Errorf("list jobs in namespace %s: %w", ns, err)
	}
	var runs []*batchv1.Job
	for i := range list.Items {
		if ownedBy(list.Items[i].OwnerReferences, "CronJob", cj.UID) {
			runs = append(runs, &list.Items[i])
		}
	}
	sort.Slice(runs, func(i, j int) bool { return runs[j].CreationTimestamp.Before(&runs[i].CreationTimestamp) })
	for i, job := range runs {
		if i >= maxJobRuns || job.Status.Succeeded > 0 && JobFailure(job) == nil {
			break
		}
		if o, r, jerr := c.collectJob(ctx, scope, ns, job.Name); jerr == nil {
			obs, refs = append(obs, o...), append(refs, r...)
		}
	}
	return obs, refs, nil
}

// terminatingObservation is set for a pod whose deletion is overdue. The
// deletion timestamp already contains the grace period.
func terminatingObservation(pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef, now time.Time) (model.Observation, bool) {
	if !Overdue(pod.DeletionTimestamp, now) {
		return model.Observation{}, false
	}
	return collect.NewObservation("resource.terminating", ref, pod.DeletionTimestamp.Time, res, map[string]any{
		"overdue_seconds": secondsSince(pod.DeletionTimestamp.Time, now),
		"finalizers":      append([]string{}, pod.Finalizers...),
		"node":            pod.Spec.NodeName,
	}, 1.0), true
}

// Overdue reports whether a deletion should have finished by now.
func Overdue(t *metav1.Time, now time.Time) bool { return t != nil && now.Sub(t.Time) > StuckAfter }

// podlessObservations finds what is broken in a namespace without a pod to show
// for it: workloads that cannot create pods, and load balancers.
func (c *run) podlessObservations(ctx context.Context, scope *collect.ScopePlan, ns string) []model.Observation {
	var obs []model.Observation
	if list, err := c.client.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{Limit: namespacePodCap}); err == nil {
		for i := range list.Items {
			if d := &list.Items[i]; PodsBlocked(d) {
				obs = append(obs, deploymentStateObservation(d, model.ResourceRef{Kind: "deployment", Namespace: ns, Name: d.Name},
					model.SourceRef{System: "k8s", Query: "list deployments"}, c.now))
			}
		}
	}
	services, _ := c.servicesInNamespace(ctx, ns)
	for i := range services {
		if LoadBalancerPending(&services[i], c.now) {
			obs = append(obs, c.loadBalancerObservations(ctx, &services[i], model.SourceRef{System: "k8s", Query: "list services"}, scope.Window)...)
		}
	}
	return obs
}

// PodsBlocked reports a Deployment whose pods the API server refuses.
func PodsBlocked(d *appsv1.Deployment) bool {
	for _, cond := range d.Status.Conditions {
		if cond.Type == appsv1.DeploymentReplicaFailure && cond.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// LoadBalancerPending reports a load balancer that should have an address by now.
func LoadBalancerPending(svc *corev1.Service, now time.Time) bool {
	return svc.Spec.Type == corev1.ServiceTypeLoadBalancer && len(svc.Status.LoadBalancer.Ingress) == 0 &&
		svc.DeletionTimestamp == nil && now.Sub(svc.CreationTimestamp.Time) > StuckAfter
}

func (c *run) loadBalancerObservations(ctx context.Context, svc *corev1.Service, ref model.SourceRef, w api.Window) []model.Observation {
	if svc.Spec.Type != corev1.ServiceTypeLoadBalancer {
		return nil
	}
	obs, _ := c.eventsFor(ctx, svc.Namespace, "Service", svc.Name, w)
	return append(obs, collect.NewObservation("loadbalancer.state", ref, svc.CreationTimestamp.Time,
		model.ResourceRef{Kind: "service", Namespace: svc.Namespace, Name: svc.Name},
		map[string]any{
			"assigned":    len(svc.Status.LoadBalancer.Ingress) > 0,
			"class":       deref(svc.Spec.LoadBalancerClass),
			"age_seconds": secondsSince(svc.CreationTimestamp.Time, c.now),
		}, 1.0))
}

// namespaceObservations reports a namespace whose deletion does not finish. The
// conditions say what is still in it.
func (c *run) namespaceObservations(ctx context.Context, name string) []model.Observation {
	if name == "" {
		return nil
	}
	ns, err := c.client.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if err != nil || !Overdue(ns.DeletionTimestamp, c.now) {
		return nil
	}
	var conditions []map[string]any
	for _, cond := range ns.Status.Conditions {
		if cond.Status == corev1.ConditionTrue {
			conditions = append(conditions, map[string]any{"type": string(cond.Type), "reason": cond.Reason, "message": cond.Message})
		}
	}
	return []model.Observation{collect.NewObservation("resource.terminating",
		model.SourceRef{System: "k8s", Query: "GET /api/v1/namespaces/" + name}, ns.DeletionTimestamp.Time,
		model.ResourceRef{Kind: "namespace", Name: name}, map[string]any{
			"overdue_seconds": secondsSince(ns.DeletionTimestamp.Time, c.now),
			"finalizers":      append([]string{}, ns.Finalizers...),
			"conditions":      conditions,
		}, 1.0)}
}

// replicaSetsOf lists the ReplicaSets of a Deployment. The namespace is listed
// once per collection.
func (c *run) replicaSetsOf(ctx context.Context, dep *appsv1.Deployment) ([]*appsv1.ReplicaSet, error) {
	items, ok := c.sets[dep.Namespace]
	if !ok {
		list, err := c.client.AppsV1().ReplicaSets(dep.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		items = list.Items
		c.sets[dep.Namespace] = items
	}
	var out []*appsv1.ReplicaSet
	for i := range items {
		if ownedBy(items[i].OwnerReferences, "Deployment", dep.UID) {
			out = append(out, &items[i])
		}
	}
	return out, nil
}

const revisionAnnotation = "deployment.kubernetes.io/revision"

func revision(rs *appsv1.ReplicaSet) int {
	n, _ := strconv.Atoi(rs.Annotations[revisionAnnotation])
	return n
}

// rolloutObservations says what the last rollout changed, by comparing the pod
// templates of the two newest revisions. It needs no Git access.
func (c *run) rolloutObservations(ctx context.Context, dep *appsv1.Deployment, res model.ResourceRef, ref model.SourceRef, w api.Window) []model.Observation {
	sets, err := c.replicaSetsOf(ctx, dep)
	if err != nil {
		return nil
	}
	var cur, prev *appsv1.ReplicaSet
	for _, rs := range sets {
		switch {
		case revision(rs) == 0:
		case cur == nil || revision(rs) > revision(cur):
			cur, prev = rs, cur
		case prev == nil || revision(rs) > revision(prev):
			prev = rs
		}
	}
	// A rollback reuses the old ReplicaSet, so its creation time says nothing
	// about when the rollback happened. Then nothing is reported.
	if cur == nil || prev == nil || cur.CreationTimestamp.Before(&prev.CreationTimestamp) || !w.Contains(cur.CreationTimestamp.Time) {
		return nil
	}
	diff := templateDiff(&prev.Spec.Template, &cur.Spec.Template)
	if len(diff) == 0 {
		return nil
	}
	return []model.Observation{collect.NewObservation("rollout.changed", ref, cur.CreationTimestamp.Time, res, map[string]any{
		"revision": revision(cur), "previous_revision": revision(prev), "changes": diff,
	}, 1.0)}
}

// templateDiff lists what differs between two pod templates. Env values,
// commands and arguments can hold a password, so only the fact that they
// changed is kept.
func templateDiff(a, b *corev1.PodTemplateSpec) []map[string]any {
	var out []map[string]any
	add := func(container, field, from, to string) {
		out = append(out, map[string]any{"container": container, "field": field, "from": from, "to": to})
	}
	compare := func(before, after []corev1.Container) {
		old := map[string]*corev1.Container{}
		for i := range before {
			old[before[i].Name] = &before[i]
		}
		for i := range after {
			n := &after[i]
			o := old[n.Name]
			delete(old, n.Name)
			if o == nil {
				add(n.Name, "container added", "", "")
				continue
			}
			if o.Image != n.Image {
				out = append(out, map[string]any{"container": n.Name, "field": "image", "image_from": o.Image, "image_to": n.Image})
			}
			for _, res := range []corev1.ResourceName{corev1.ResourceMemory, corev1.ResourceCPU} {
				if x, y := quantity(o.Resources.Limits, res), quantity(n.Resources.Limits, res); x != y {
					add(n.Name, string(res)+" limit", x, y)
				}
				if x, y := quantity(o.Resources.Requests, res), quantity(n.Resources.Requests, res); x != y {
					add(n.Name, string(res)+" request", x, y)
				}
			}
			for _, name := range changedEnv(o.Env, n.Env) {
				out = append(out, map[string]any{"container": n.Name, "field": "env", "env": name})
			}
			if !reflect.DeepEqual(o.EnvFrom, n.EnvFrom) {
				add(n.Name, "env sources", "", "")
			}
			if !reflect.DeepEqual(o.Command, n.Command) || !reflect.DeepEqual(o.Args, n.Args) {
				add(n.Name, "command or arguments", "", "")
			}
			if !reflect.DeepEqual(o.LivenessProbe, n.LivenessProbe) || !reflect.DeepEqual(o.ReadinessProbe, n.ReadinessProbe) || !reflect.DeepEqual(o.StartupProbe, n.StartupProbe) {
				add(n.Name, "probes", "", "")
			}
			if !reflect.DeepEqual(o.Ports, n.Ports) {
				add(n.Name, "ports", "", "")
			}
			if !reflect.DeepEqual(o.VolumeMounts, n.VolumeMounts) {
				add(n.Name, "volume mounts", "", "")
			}
			if !reflect.DeepEqual(o.SecurityContext, n.SecurityContext) {
				add(n.Name, "security context", "", "")
			}
		}
		for i := range before {
			if old[before[i].Name] != nil {
				add(before[i].Name, "container removed", "", "")
			}
		}
	}
	compare(a.Spec.InitContainers, b.Spec.InitContainers)
	compare(a.Spec.Containers, b.Spec.Containers)
	if !reflect.DeepEqual(a.Spec.Volumes, b.Spec.Volumes) {
		add("", "volumes", "", "")
	}
	if !reflect.DeepEqual(a.Spec.NodeSelector, b.Spec.NodeSelector) || !reflect.DeepEqual(a.Spec.Affinity, b.Spec.Affinity) || !reflect.DeepEqual(a.Spec.Tolerations, b.Spec.Tolerations) {
		add("", "scheduling rules", "", "")
	}
	if a.Spec.ServiceAccountName != b.Spec.ServiceAccountName {
		add("", "service account", "", "")
	}
	return out
}

func quantity(l corev1.ResourceList, name corev1.ResourceName) string {
	if q, ok := l[name]; ok {
		return q.String()
	}
	return "none"
}

// changedEnv names the variables that were added, removed or changed.
func changedEnv(a, b []corev1.EnvVar) []string {
	old := map[string]corev1.EnvVar{}
	for _, e := range a {
		old[e.Name] = e
	}
	var out []string
	for _, e := range b {
		if o, ok := old[e.Name]; !ok || !reflect.DeepEqual(o, e) {
			out = append(out, e.Name)
		}
		delete(old, e.Name)
	}
	for name := range old {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// unmatchedPorts compares the target ports of a service with the ports its pods
// declare. A name nobody declares never gets an endpoint. A number nobody
// declares may still work, because declaring a port is optional, so it is only
// reported when no port of the service matches a declared one.
func unmatchedPorts(svc *corev1.Service, pods []*corev1.Pod) (named []string, numbers []string) {
	names, declared := map[string]bool{}, map[int32]bool{}
	for _, p := range pods {
		containers := append(append([]corev1.Container{}, p.Spec.InitContainers...), p.Spec.Containers...)
		for i := range containers {
			for _, port := range containers[i].Ports {
				declared[port.ContainerPort] = true
				if port.Name != "" {
					names[port.Name] = true
				}
			}
		}
	}
	if len(pods) == 0 {
		return nil, nil
	}
	matched := false
	for _, p := range svc.Spec.Ports {
		if p.TargetPort.Type == intstr.String {
			if names[p.TargetPort.StrVal] {
				matched = true
			} else {
				named = append(named, p.TargetPort.StrVal)
			}
			continue
		}
		n := p.TargetPort.IntVal
		if n == 0 {
			n = p.Port
		}
		if declared[n] {
			matched = true
		} else {
			numbers = append(numbers, strconv.Itoa(int(n)))
		}
	}
	if matched || len(declared) == 0 {
		numbers = nil
	}
	return named, numbers
}

// restartedAfterCrash reports a container that runs again after it failed
// inside the window.
func restartedAfterCrash(pod *corev1.Pod, container string, w api.Window) bool {
	for _, st := range pod.Status.ContainerStatuses {
		t := st.LastTerminationState.Terminated
		if st.Name == container && st.State.Running != nil && t != nil && t.ExitCode != 0 && w.Contains(t.FinishedAt.Time) {
			return true
		}
	}
	return false
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

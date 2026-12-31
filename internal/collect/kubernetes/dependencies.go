package kubernetes

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/GlediLami/kubetective/internal/collect"
	"github.com/GlediLami/kubetective/internal/model"
)

// Dependencies between workloads are not declared anywhere in Kubernetes. They
// can be read from the pod spec: a probe, an init container, an env variable
// or an argument that names a Service in the cluster.
//
// Values are matched against the names of Services and then dropped. Only the
// name of the Service and the place it was found are kept, because an env
// value can hold a password. The same goes for the ConfigMaps a pod uses. A
// Secret is never read.

const (
	// maxDependencyDepth: frontend -> backend -> database.
	maxDependencyDepth = 2
	// maxDependents bounds the blast radius list.
	maxDependents = 20
	// podListCap bounds the pod list used to look behind a service.
	podListCap = 1000
	// maxConfigMaps bounds how many ConfigMaps one collection reads, and
	// maxConfigValue how much of one value is searched.
	maxConfigMaps  = 100
	maxConfigValue = 64 << 10
)

// reference is one mention of a service in a pod spec.
type reference struct {
	service   string
	namespace string
	viaKind   string // probe | init | env | config | args
	via       string
	exists    bool
	// wrong is a port the pod calls and the service does not have.
	wrong *wrongPort
}

type wrongPort struct{ port, viaKind, via string }

var viaRank = map[string]int{"probe": 0, "init": 1, "env": 2, "config": 3, "args": 4}

// addressKeyRE matches env names that hold the address of something. A value
// like "backend" only counts as a host under such a name.
var addressKeyRE = regexp.MustCompile(`(?i)(host|addr|url|uri|endpoint|server|upstream|backend|dsn|broker|service)`)

// svcHostRE matches an explicit in-cluster host: name.ns.svc
var svcHostRE = regexp.MustCompile(`\b([a-z0-9](?:[-a-z0-9]*[a-z0-9])?)\.([a-z0-9](?:[-a-z0-9]*[a-z0-9])?)\.svc\b`)

// mentions reports whether text uses name as a host. With loose set, the bare
// word counts too ("nc -z db 5432").
func mentions(text, name, ns string, loose bool) bool {
	for from := 0; ; {
		i := strings.Index(text[from:], name)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(name)
		from = start + 1
		if start > 0 && isNameChar(text[start-1]) {
			continue
		}
		rest := text[end:]
		if rest != "" && isNameChar(rest[0]) && rest[0] != '.' {
			continue
		}
		switch {
		case strings.HasPrefix(rest, "."+ns+".svc"), rest == "."+ns, strings.HasPrefix(rest, "."+ns+":"), strings.HasPrefix(rest, "."+ns+"/"):
			return true
		case strings.HasPrefix(rest, "."):
			continue // backend.example.com is another host
		case len(rest) > 1 && rest[0] == ':' && rest[1] >= '0' && rest[1] <= '9':
			return true
		case strings.HasSuffix(text[:start], "://"), strings.HasSuffix(text[:start], "@"):
			return true
		case loose:
			return true
		}
	}
}

// calledPort returns the port that text uses with a service, or "": the one
// written behind the name, or the default of an http or https address. With loose
// set, "nc -z db 5432" counts too.
func calledPort(text, name, ns string, loose bool) string {
	gap := `:`
	if loose {
		gap = `(?::|\s+)`
	}
	host := regexp.QuoteMeta(name) + `(?:\.` + regexp.QuoteMeta(ns) + `(?:\.svc(?:\.cluster\.local)?)?)?`
	for _, m := range regexp.MustCompile(`(^|[^\w.-])`+host+gap+`(\d{1,5})(?:[^\w.@]|$)`).FindAllStringSubmatchIndex(text, -1) {
		before, port := text[:m[3]], text[m[4]:m[5]]
		// postgres:16 is more likely an image than a call.
		if n, _ := strconv.Atoi(port); n < 80 && !strings.HasSuffix(before, "://") && !strings.HasSuffix(before, "@") || imageFlagRE.MatchString(before) {
			continue
		}
		return port
	}
	if m := regexp.MustCompile(`(https?)://(?:[^\s/@]*@)?` + host + `(?:[/?"'\s]|$)`).FindStringSubmatch(text); m != nil {
		return map[string]string{"http": "80", "https": "443"}[m[1]]
	}
	return ""
}

var (
	imageFlagRE = regexp.MustCompile(`(?i)image\S*[=:\s]\s*["']?$`)
	userInfoRE  = regexp.MustCompile(`[^\s"'@]*:[^\s"']*@`)
)

// withoutLogin cuts user and password out of the addresses in a text. The user
// can have the name of a service, and the password can look like a port.
func withoutLogin(text string) string { return userInfoRE.ReplaceAllString(text, "@") }

func isNameChar(b byte) bool {
	return b == '-' || b == '_' || b == '.' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// references lists the services a pod mentions, strongest place first and one
// entry per service. Services that select the pod itself are left out.
func (c *run) references(ctx context.Context, pod *corev1.Pod, configMaps bool) []reference {
	services, err := c.servicesInNamespace(ctx, pod.Namespace)
	if err != nil {
		return nil
	}
	found := map[string]reference{}
	wrong := map[string]*wrongPort{}
	note := func(r reference) {
		key := r.namespace + "/" + r.service
		cur, ok := found[key]
		// The text breaks ties, because a map walk must not change the record.
		if !ok || viaRank[r.viaKind] < viaRank[cur.viaKind] || (r.viaKind == cur.viaKind && r.via < cur.via) {
			found[key] = r
		}
	}
	scan := func(text, viaKind, via string, loose bool) {
		if text == "" {
			return
		}
		text = withoutLogin(text)
		for i := range services {
			s := &services[i]
			own := len(s.Spec.Selector) > 0 && labelsMatch(s.Spec.Selector, pod.Labels)
			if own || s.Spec.Type == corev1.ServiceTypeExternalName {
				continue
			}
			if mentions(text, s.Name, s.Namespace, loose) {
				if p := calledPort(text, s.Name, s.Namespace, loose); p != "" && s.Spec.ClusterIP != corev1.ClusterIPNone && len(s.Spec.Ports) > 0 && !hasPort(s, p) {
					key := s.Namespace + "/" + s.Name
					w := &wrongPort{p, viaKind, via}
					if cur := wrong[key]; cur == nil || viaRank[viaKind] < viaRank[cur.viaKind] || (viaKind == cur.viaKind && via < cur.via) {
						wrong[key] = w
					}
				}
				note(reference{service: s.Name, namespace: s.Namespace, viaKind: viaKind, via: via, exists: true})
			}
		}
		// name.ns.svc is unambiguous, so it also proves a missing service.
		for _, g := range svcHostRE.FindAllStringSubmatch(text, -1) {
			if g[2] != pod.Namespace {
				continue
			}
			known := false
			for i := range services {
				known = known || services[i].Name == g[1]
			}
			if !known {
				note(reference{service: g[1], namespace: g[2], viaKind: viaKind, via: via})
			}
		}
	}
	// config searches one value of a ConfigMap. A file can hold several lines
	// like "db_host: stock-db", where the bare word counts because of its key.
	config := func(name, key, as, value string, init bool) {
		if len(value) > maxConfigValue {
			value = value[:maxConfigValue]
		}
		kind, via := "config", fmt.Sprintf("key %s of ConfigMap %s", key, name)
		if init {
			kind = "init"
		}
		scan(value, kind, via, addressKeyRE.MatchString(as) && isBareHost(value))
		for _, m := range configLineRE.FindAllStringSubmatch(value, -1) {
			if addressKeyRE.MatchString(m[1]) {
				scan(m[2], kind, via, true)
			}
		}
	}
	container := func(ctr *corev1.Container, init bool) {
		kind, where := "args", "arguments of container "+ctr.Name
		if init {
			kind, where = "init", "init container "+ctr.Name
		}
		scan(strings.Join(append(append([]string{}, ctr.Command...), ctr.Args...), " "), kind, where, init)
		for _, e := range ctr.Env {
			envKind := "env"
			if init {
				envKind = "init"
			}
			scan(e.Value, envKind, "env "+e.Name, addressKeyRE.MatchString(e.Name) && isBareHost(e.Value))
		}
		for _, e := range ctr.Env {
			if !configMaps || e.ValueFrom == nil || e.ValueFrom.ConfigMapKeyRef == nil {
				continue
			}
			r := e.ValueFrom.ConfigMapKeyRef
			if v, ok := c.configMap(ctx, pod.Namespace, r.Name)[r.Key]; ok {
				config(r.Name, r.Key, e.Name, v, init)
			}
		}
		for _, e := range ctr.EnvFrom {
			if !configMaps || e.ConfigMapRef == nil {
				continue
			}
			for k, v := range c.configMap(ctx, pod.Namespace, e.ConfigMapRef.Name) {
				config(e.ConfigMapRef.Name, k, k, v, init)
			}
		}
		for name, p := range map[string]*corev1.Probe{"liveness": ctr.LivenessProbe, "readiness": ctr.ReadinessProbe, "startup": ctr.StartupProbe} {
			if p == nil {
				continue
			}
			if p.Exec != nil {
				scan(strings.Join(p.Exec.Command, " "), "probe", name+" probe", true)
			}
			if p.HTTPGet != nil {
				scan(p.HTTPGet.Host, "probe", name+" probe", true)
			}
			if p.TCPSocket != nil {
				scan(p.TCPSocket.Host, "probe", name+" probe", true)
			}
		}
	}
	for i := range pod.Spec.InitContainers {
		container(&pod.Spec.InitContainers[i], true)
	}
	for i := range pod.Spec.Containers {
		container(&pod.Spec.Containers[i], false)
	}
	for i := range pod.Spec.Volumes {
		cm := pod.Spec.Volumes[i].ConfigMap
		if !configMaps || cm == nil || cm.Name == rootCAConfigMap {
			continue
		}
		for k, v := range c.configMap(ctx, pod.Namespace, cm.Name) {
			config(cm.Name, k, k, v, false)
		}
	}
	out := make([]reference, 0, len(found))
	for key, r := range found {
		r.wrong = wrong[key]
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].service < out[j].service })
	return out
}

// rootCAConfigMap is mounted into every pod and only holds a certificate.
const rootCAConfigMap = "kube-root-ca.crt"

// configLineRE matches "key: word" and "key=word" in a config file.
var configLineRE = regexp.MustCompile(`(?m)^[\s"'-]*([\w.-]+)["']?\s*[:=]\s*["']?([a-z0-9][-a-z0-9.]*(?::\d+)?)["']?,?\s*$`)

// configMap returns the text values of a ConfigMap, read once per collection.
// One that is missing or not readable is empty.
func (c *run) configMap(ctx context.Context, ns, name string) map[string]string {
	k := ns + "/" + name
	if d, ok := c.configMaps[k]; ok {
		return d
	}
	if len(c.configMaps) >= maxConfigMaps {
		return nil
	}
	var data map[string]string
	if cm, err := c.client.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
		data = map[string]string{}
		for k := range cm.BinaryData {
			data[k] = "" // the file is there, and it holds no text
		}
		for k, v := range cm.Data {
			data[k] = v
		}
	} else {
		c.unreadFor(err, "configmaps", ns, lost("configmaps"), needTrouble)
	}
	c.configMaps[k] = data
	return data
}

// isBareHost reports whether an env value is one word, like "db".
func isBareHost(v string) bool { return v != "" && !strings.ContainsAny(v, " \t\n,;/") }

// dependencyObservations emits one dependency.state per service the pod calls,
// with what is broken behind that service. The pods behind it are summarised
// here and not collected as evidence: they belong to another workload, and
// their failures must not be read as failures of the target.
func (c *run) dependencyObservations(ctx context.Context, pod *corev1.Pod, res model.ResourceRef, ref model.SourceRef) []model.Observation {
	var obs []model.Observation
	for _, r := range c.references(ctx, pod, true) {
		payload := map[string]any{
			"service":  r.service,
			"via_kind": r.viaKind,
			"via":      r.via,
			"exists":   r.exists,
		}
		if r.namespace != pod.Namespace {
			payload["in_namespace"] = r.namespace
		}
		ts := pod.CreationTimestamp.Time
		if r.exists {
			svc := c.service(ctx, r.namespace, r.service)
			if svc == nil {
				continue
			}
			ready, total, known := c.endpointsCount(ctx, svc)
			if !known {
				continue
			}
			payload["ready_endpoints"], payload["total_endpoints"] = ready, total
			if ready > 0 && !podReady(pod) {
				c.behindService(ctx, svc, payload)
			}
			if names, dir := c.serviceBlocked(ctx, pod, svc); len(names) > 0 {
				payload["blocked_by"], payload["blocked_direction"] = names, dir
			}
			if r.wrong != nil {
				var ports []string
				for _, p := range svc.Spec.Ports {
					ports = append(ports, fmt.Sprint(p.Port))
				}
				payload["missing_port"], payload["service_ports"] = r.wrong.port, ports
				payload["via_kind"], payload["via"] = r.wrong.viaKind, r.wrong.via
			}
			if ready == 0 {
				c.noteOwner("service", svc.Namespace, svc.Name, svc.ObjectMeta)
				if len(c.podsSelectedBy(ctx, svc)) == 0 {
					c.scaledToZero(ctx, svc.Namespace, svc.Spec.Selector, payload)
				}
				bad, reason := c.failingPodBehind(ctx, svc)
				if bad != nil {
					payload["failing_pod"], payload["failing_reason"] = bad.Name, reason
					notePull(payload, "failing_", bad)
					if root, behind := c.rootService(ctx, bad, map[string]bool{r.service: true}, maxDependencyDepth-1); root != nil {
						payload["root_service"] = root.service
						if behind != nil {
							payload["root_failing_pod"], payload["root_failing_reason"] = behind.Name, PodProblem(behind)
							notePull(payload, "root_failing_", behind)
						}
						if root.namespace != pod.Namespace {
							payload["root_namespace"] = root.namespace
						}
						if !root.exists {
							payload["root_missing"] = true
						}
					}
				}
			}
		} else {
			payload["ready_endpoints"], payload["total_endpoints"] = 0, 0
			if services, err := c.servicesInNamespace(ctx, r.namespace); err == nil {
				c.whereNamed(ctx, pod, "", r.service, r.service, services, payload)
			}
		}
		obs = append(obs, collect.NewObservation("dependency.state", ref, ts, res, payload, 1.0))
	}
	return obs
}

// rootService follows a failing pod to the service it waits for itself, and
// returns the broken pod behind that service too, when there is one.
func (c *run) rootService(ctx context.Context, pod *corev1.Pod, seen map[string]bool, depth int) (*reference, *corev1.Pod) {
	if depth <= 0 {
		return nil, nil
	}
	for _, r := range c.references(ctx, pod, true) {
		if seen[r.service] {
			continue
		}
		seen[r.service] = true
		if !r.exists {
			return &r, nil
		}
		svc := c.service(ctx, r.namespace, r.service)
		if svc == nil {
			continue
		}
		if ready, _, known := c.endpointsCount(ctx, svc); ready > 0 || !known {
			continue
		}
		bad, _ := c.failingPodBehind(ctx, svc)
		if bad != nil {
			if deeper, behind := c.rootService(ctx, bad, seen, depth-1); deeper != nil {
				return deeper, behind
			}
		}
		c.noteOwner("service", svc.Namespace, svc.Name, svc.ObjectMeta)
		return &r, bad
	}
	return nil, nil
}

// startMessage is what the runtime says about a container that it does not start.
func startMessage(pod *corev1.Pod) string {
	for _, list := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, st := range list {
			if w := st.State.Waiting; w != nil && (w.Reason == "RunContainerError" || w.Reason == "CreateContainerError") {
				return w.Message
			}
		}
	}
	return ""
}

// notePull records why an image of a pod cannot be pulled, or a container not
// started. The names of the pull
// secrets tell whether the login belongs to the workload or to the node.
func notePull(payload map[string]any, prefix string, pod *corev1.Pod) {
	if w := waitsForImage(pod); w != nil {
		payload[prefix+"message"], payload[prefix+"pull_secrets"] = w.Message, pullSecrets(pod)
	} else if m := startMessage(pod); m != "" {
		payload[prefix+"message"] = m
	}
}

func waitsForImage(pod *corev1.Pod) *corev1.ContainerStateWaiting {
	for _, list := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, st := range list {
			if w := st.State.Waiting; w != nil && pullFailed(w.Reason) {
				return w
			}
		}
	}
	return nil
}

func pullFailed(reason string) bool {
	switch reason {
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "ErrImageNeverPull", "SignatureValidationFailed", "RegistryUnavailable":
		return true
	}
	return false
}

// pullSecrets lists the pull secrets of a pod by name. Kubernetes copies the ones
// of the ServiceAccount into the pod when it is created.
func pullSecrets(pod *corev1.Pod) []any {
	out := []any{}
	for _, s := range pod.Spec.ImagePullSecrets {
		if s.Name != "" {
			out = append(out, s.Name)
		}
	}
	return out
}

// failingPodBehind returns the first broken pod a service selects, by name.
func (c *run) failingPodBehind(ctx context.Context, svc *corev1.Service) (*corev1.Pod, string) {
	for _, p := range c.podsSelectedBy(ctx, svc) {
		if reason := PodProblem(p); reason != "" {
			return p, reason
		}
	}
	return nil, ""
}

// podsSelectedBy lists the pods a service selects.
func (c *run) podsSelectedBy(ctx context.Context, svc *corev1.Service) []*corev1.Pod {
	if len(svc.Spec.Selector) == 0 {
		return nil
	}
	var out []*corev1.Pod
	pods, _ := c.podsInNamespace(ctx, svc.Namespace)
	for i := range pods {
		if labelsMatch(svc.Spec.Selector, pods[i].Labels) {
			out = append(out, &pods[i])
		}
	}
	return out
}

// dependentObservations lists the workloads that call a service in front of
// the given pods: the blast radius of the target.
func (c *run) dependentObservations(ctx context.Context, ns string, targets []*corev1.Pod, ref model.SourceRef) []model.Observation {
	services, err := c.servicesInNamespace(ctx, ns)
	if err != nil || len(targets) == 0 {
		return nil
	}
	front := map[string]bool{}
	for i := range services {
		for _, p := range targets {
			if len(services[i].Spec.Selector) > 0 && labelsMatch(services[i].Spec.Selector, p.Labels) {
				front[services[i].Name] = true
			}
		}
	}
	if len(front) == 0 {
		return nil
	}
	pods, err := c.podsInNamespace(ctx, ns)
	if err != nil {
		return nil
	}
	type hit struct {
		service string
		failing bool
	}
	hits := map[string]*hit{}
	for i := range pods {
		p := &pods[i]
		// The ConfigMaps of a healthy pod are nobody's business here.
		for _, r := range c.references(ctx, p, PodProblem(p) != "") {
			if !front[r.service] {
				continue
			}
			w := WorkloadName(p)
			if hits[w] == nil {
				hits[w] = &hit{service: r.service}
			}
			hits[w].failing = hits[w].failing || PodProblem(p) != ""
		}
	}
	names := make([]string, 0, len(hits))
	for n := range hits {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) > maxDependents {
		names = names[:maxDependents]
	}
	var obs []model.Observation
	for _, n := range names {
		obs = append(obs, collect.NewObservation("dependency.dependent", ref, targets[0].CreationTimestamp.Time,
			model.ResourceRef{Kind: "service", Namespace: ns, Name: hits[n].service},
			map[string]any{"dependent": n, "failing": hits[n].failing}, 1.0))
	}
	return obs
}

// WorkloadName is the name of the workload a pod belongs to. A ReplicaSet name
// is the Deployment name plus a hash, so the hash is cut off.
func WorkloadName(p *corev1.Pod) string {
	for _, o := range p.OwnerReferences {
		if o.Kind == "ReplicaSet" {
			if h := p.Labels["pod-template-hash"]; h != "" {
				return strings.TrimSuffix(o.Name, "-"+h)
			}
		}
		return o.Name
	}
	return p.Name
}

// cronJobRE matches the Jobs of a CronJob, which end in the scheduled minute.
var cronJobRE = regexp.MustCompile(`^(.+)-\d{8,}$`)

// WorkloadOf is the controller a user would name: the Deployment, not its
// ReplicaSet, and the CronJob, not one of its Jobs. A failed Job is kept until
// the next one fails, so only the CronJob shows that later runs succeeded.
func WorkloadOf(p *corev1.Pod) model.ResourceRef {
	ref := model.ResourceRef{Kind: "pod", Namespace: p.Namespace, Name: p.Name}
	// Static pods are owned by their node, which is not a workload.
	if len(p.OwnerReferences) == 0 || p.OwnerReferences[0].Kind == "Node" {
		return ref
	}
	o := p.OwnerReferences[0]
	ref.Kind, ref.Name = strings.ToLower(o.Kind), WorkloadName(p)
	if o.Kind == "ReplicaSet" && ref.Name != o.Name {
		ref.Kind = "deployment"
	}
	if m := cronJobRE.FindStringSubmatch(o.Name); o.Kind == "Job" && m != nil {
		ref.Kind, ref.Name = "cronjob", m[1]
	}
	return ref
}

// PodProblem names what is wrong with a pod right now, or "" when nothing is.
func PodProblem(p *corev1.Pod) string {
	if p.Status.Phase == corev1.PodSucceeded || p.DeletionTimestamp != nil {
		return ""
	}
	if p.Status.Phase == corev1.PodFailed {
		if p.Status.Reason != "" {
			return p.Status.Reason
		}
		return "Failed"
	}
	for _, list := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses} {
		for _, s := range list {
			if w := s.State.Waiting; w != nil && w.Reason != "" && w.Reason != "ContainerCreating" && w.Reason != "PodInitializing" {
				return w.Reason
			}
			if t := s.State.Terminated; t != nil && t.ExitCode != 0 {
				if t.Reason != "" {
					return t.Reason
				}
				return fmt.Sprintf("exit code %d", t.ExitCode)
			}
		}
	}
	if p.Status.Phase == corev1.PodPending {
		return "Pending"
	}
	for _, cond := range p.Status.Conditions {
		if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionFalse {
			return "NotReady"
		}
	}
	return ""
}

// service returns one service from the cached list.
func (c *run) service(ctx context.Context, ns, name string) *corev1.Service {
	list, err := c.servicesInNamespace(ctx, ns)
	if err != nil {
		return nil
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

// podsInNamespace lists a namespace's pods once per collection, sorted by name.
func (c *run) podsInNamespace(ctx context.Context, ns string) ([]corev1.Pod, error) {
	pods, err := c.listPods(ctx, ns)
	c.unread(err, "pods", ns)
	return pods, err
}

// listPods is podsInNamespace for a caller that judges a refusal itself.
func (c *run) listPods(ctx context.Context, ns string) ([]corev1.Pod, error) {
	if l, ok := c.pods[ns]; ok {
		return l.items, l.err
	}
	list, err := collect.List(ctx, "pods/"+ns, func() (*corev1.PodList, error) {
		return c.client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{Limit: podListCap})
	})
	l := podList{err: err}
	if err == nil {
		l.items, l.next = slices.Clone(list.Items), list.Continue
		sort.Slice(l.items, func(i, j int) bool { return l.items[i].Name < l.items[j].Name })
	}
	c.pods[ns] = l
	return l.items, l.err
}

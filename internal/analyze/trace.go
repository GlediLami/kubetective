package analyze

import (
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// scope says where the facts of a piece of evidence live, seen from the
// resource in its id.
type scope int

const (
	onSelf     scope = iota // the resource itself
	onWorkload              // names that overlap, as configregression matches them: api, api-7f84c9, api-app
	anywhere                // cluster-wide facts, such as a node condition
)

type traceRule struct {
	scope scope
	match func(o model.Observation, label string) bool
}

func kind(kinds ...string) func(model.Observation, string) bool {
	return func(o model.Observation, _ string) bool {
		for _, k := range kinds {
			if o.Kind == k {
				return true
			}
		}
		return false
	}
}

func event(reasons ...string) func(model.Observation, string) bool {
	return func(o model.Observation, _ string) bool {
		return o.Kind == "event.recorded" && contains(reasons, str(o.Payload, "reason"))
	}
}

func anyOf(fs ...func(model.Observation, string) bool) func(model.Observation, string) bool {
	return func(o model.Observation, l string) bool {
		for _, f := range fs {
			if f(o, l) {
				return true
			}
		}
		return false
	}
}

// quoted matches facts whose message appears in the label. Labels cut long
// messages, at the end or in the middle, and put an ellipsis there.
func quoted(f func(model.Observation, string) bool) func(model.Observation, string) bool {
	return func(o model.Observation, label string) bool {
		msg := str(o.Payload, "message")
		if !f(o, label) || msg == "" {
			return false
		}
		if cut, ok := strings.CutSuffix(label, "…"); ok {
			_, cut, _ = strings.Cut(cut, ": ")
			return cut != "" && strings.HasPrefix(msg, cut)
		}
		if front, back, ok := strings.Cut(label, " … "); ok {
			_, front, _ = strings.Cut(front, ": ")
			msg = strings.TrimSpace(msg)
			return front != "" && strings.HasPrefix(msg, front) && strings.HasSuffix(msg, back)
		}
		return strings.Contains(label, msg)
	}
}

func condition(typ string) func(model.Observation, string) bool {
	return func(o model.Observation, _ string) bool {
		return o.Kind == "node.condition" && str(o.Payload, "status") == "True" && (typ == "" || strings.EqualFold(str(o.Payload, "type"), typ))
	}
}

func oomKill(o model.Observation, _ string) bool {
	return (o.Kind == "container.terminated" && str(o.Payload, "reason") == "OOMKilled") ||
		(o.Kind == "container.waiting" && str(o.Payload, "last_reason") == "OOMKilled") ||
		(o.Kind == "event.recorded" && str(o.Payload, "reason") == "OOMKilling")
}

func crash(o model.Observation, _ string) bool {
	return (o.Kind == "container.terminated" && str(o.Payload, "reason") != "Completed") ||
		(o.Kind == "container.waiting" && str(o.Payload, "reason") == "CrashLoopBackOff")
}

func waiting(o model.Observation, _ string) bool { return o.Kind == "container.waiting" }

// failing is any fact that shows a workload is down.
func failing(o model.Observation, l string) bool {
	return crash(o, l) || waiting(o, l) || (o.Kind == "pod.state" && str(o.Payload, "phase") == "Pending")
}

func commitNamed(o model.Observation, label string) bool {
	sha := str(o.Payload, "sha")
	return o.Kind == "git.commit" && sha != "" && strings.Contains(label, sha)
}

func hasRestarts(o model.Observation, _ string) bool {
	n, ok := PayloadInt64(o.Payload, "restarts")
	return ok && n > 0 && strings.HasPrefix(o.Kind, "container.")
}

// dependencyNamed matches the dependency whose service the label names.
func dependencyNamed(o model.Observation, label string) bool {
	if o.Kind != "dependency.state" {
		return false
	}
	for _, k := range []string{"service", "failing_pod", "via", "root_service"} {
		if v := str(o.Payload, k); v != "" && strings.Contains(label, v) {
			return true
		}
	}
	return false
}

func metric(name string) func(model.Observation, string) bool {
	return func(o model.Observation, _ string) bool {
		return o.Kind == "metric.series" && strings.Contains(str(o.Payload, "metric"), name)
	}
}

// traceRules names, for every kind of evidence, the facts it was read from. The
// key is the evidence id without the resource. A new kind of evidence needs a
// line here: TestEvidenceIsTraceable fails without one.
var traceRules = map[string]traceRule{
	"configregression.commit":       {onWorkload, commitNamed},
	"configregression.recency":      {onWorkload, kind("git.commit")},
	"configregression.change":       {onWorkload, anyOf(kind("deployment.state", "workload.state", "job.state"), event("ScalingReplicaSet"))},
	"configregression.gitops":       {onSelf, kind("gitops.state")},
	"configregression.hint":         {onSelf, kind("gitops.state")},
	"configregression.symptom":      {anywhere, failing}, // the analyzer asks for any failure in the record
	"configregression.diff":         {onWorkload, kind("git.commit")},
	"configregression.unrelated":    {onWorkload, kind("git.commit")},
	"configregression.upstream":     {anywhere, dependencyNamed},
	"configregression.rollout":      {onWorkload, kind("rollout.changed")},
	"configregression.earlier":      {onWorkload, crash},
	"configregression.old":          {onWorkload, kind("git.commit")},
	"configregression.nodepressure": {anywhere, condition("")},

	"oom.terminated":    {onSelf, oomKill},
	"oom.limit":         {onSelf, kind("container.spec")},
	"oom.repro":         {onSelf, anyOf(oomKill, hasRestarts)},
	"oom.temporal":      {onSelf, oomKill},
	"oom.metric-breach": {onSelf, metric("memory")},
	"oom.metric-growth": {onSelf, metric("memory")},
	"oom.nodepressure":  {anywhere, condition("MemoryPressure")},

	"crashloop.waiting":   {onSelf, crash},
	"crashloop.exit":      {onSelf, crash},
	"crashloop.restarts":  {onSelf, hasRestarts},
	"crashloop.logs":      {onSelf, kind("log.snippet")},
	"crashloop.exit-logs": {onSelf, kind("log.snippet")},
	"crashloop.oom":       {onSelf, oomKill},
	"crashloop.upstream":  {onSelf, dependencyNamed},

	"crashloop.dnspolicy":   {onSelf, kind("network.dns")},
	"crashloop.hostdns":     {onSelf, kind("network.hostdns")},
	"initblocked.hostdns":   {onSelf, kind("network.hostdns")},
	"probe.hostdns":         {onSelf, kind("network.hostdns")},
	"hostdns.network":       {onSelf, kind("network.hostdns")},
	"hostdns.log":           {onSelf, kind("log.snippet")},
	"hostdns.broken":        {onSelf, anyOf(kind("pod.state"), waiting)},
	"initblocked.dnspolicy": {onSelf, kind("network.dns")},
	"crashloop.netpolicy":   {onSelf, dependencyNamed},
	"initblocked.netpolicy": {onSelf, dependencyNamed},
	"probe.netpolicy":       {onSelf, dependencyNamed},

	"crashloop.probekill": {onSelf, func(o model.Observation, _ string) bool { return probeKill(o) }},
	"probe.kill":          {onSelf, func(o model.Observation, _ string) bool { return probeKill(o) }},

	"crashloop.killed":      {onSelf, anyOf(crash, kind("container.spec"))},
	"crashloop.killnode":    {anywhere, anyOf(event("SystemOOM"), event("Rebooted"), condition("MemoryPressure"))},
	"crashloop.dnsdown":     {anywhere, coreDNS},
	"crashloop.configfile":  {onSelf, anyOf(kind("log.snippet"), kind("container.spec"))},
	"crashloop.missingfile": {onSelf, anyOf(kind("log.snippet"), kind("container.spec"))},
	"crashloop.readonly":    {onSelf, anyOf(kind("log.snippet"), kind("container.spec"))},
	"crashloop.denied":      {onSelf, anyOf(kind("log.snippet"), kind("container.spec"))},
	"job.configfile":        {onWorkload, anyOf(kind("log.snippet"), kind("container.spec"))},
	"job.missingfile":       {onWorkload, anyOf(kind("log.snippet"), kind("container.spec"))},
	"job.readonly":          {onWorkload, anyOf(kind("log.snippet"), kind("container.spec"))},
	"job.denied":            {onWorkload, anyOf(kind("log.snippet"), kind("container.spec"))},
	"unreached.call":        {onSelf, kind("log.snippet")},
	"unreached.probe":       {onSelf, event("Unhealthy")},
	"unreached.young":       {onSelf, kind("pod.state")},
	"unreached.broken":      {onSelf, kind("container.running", "pod.state")},
	"probe.unreached":       {onSelf, kind("log.snippet")},

	"probe.event":    {onSelf, event("Unhealthy")},
	"probe.message":  {onSelf, quoted(event("Unhealthy"))},
	"probe.restart":  {onSelf, hasRestarts},
	"probe.oom":      {onSelf, oomKill},
	"probe.cpu":      {onSelf, kind("container.spec")},
	"probe.upstream": {onSelf, dependencyNamed},
	"probe.exit":     {onSelf, crash},
	"probe.callsout": {onSelf, event("Unhealthy")},

	"cputhrottle.timeouts":  {onSelf, event("Unhealthy")},
	"cputhrottle.throttled": {onSelf, metric("cfs")},
	"cputhrottle.limit":     {onSelf, kind("container.spec")},

	"imagepull.waiting": {onSelf, waiting},
	"imagepull.message": {onSelf, quoted(waiting)},
	"imagepull.image":   {onSelf, kind("container.spec")},

	"missingref.named":   {onSelf, anyOf(event("FailedMount", "Failed"), waiting)},
	"missingref.waiting": {onSelf, waiting},
	"missingref.repeats": {onSelf, event("FailedMount", "Failed")},

	"initblocked.pending":  {onSelf, waiting},
	"initblocked.running":  {onSelf, kind("container.running")},
	"initblocked.log":      {onSelf, kind("log.snippet")},
	"initblocked.upstream": {onSelf, dependencyNamed},

	"eviction.evicted": {onSelf, evicted},
	"eviction.limit":   {onSelf, evicted},
	"eviction.repeats": {anywhere, evicted},

	"upstream.endpoints": {onSelf, dependencyNamed},
	"upstream.calls":     {onSelf, dependencyNamed},
	"upstream.behind":    {onSelf, dependencyNamed},
	"upstream.root":      {onSelf, dependencyNamed},
	"upstream.noanswer":  {onSelf, event("Unhealthy")},
	"upstream.neverran":  {onSelf, waiting},
	"upstream.oom":       {onSelf, oomKill},

	"nodepressure.message":            {onSelf, condition("")},
	"nodepressure.memorypressure":     {onSelf, condition("MemoryPressure")},
	"nodepressure.diskpressure":       {onSelf, condition("DiskPressure")},
	"nodepressure.pidpressure":        {onSelf, condition("PIDPressure")},
	"nodepressure.networkunavailable": {onSelf, condition("NetworkUnavailable")},
	"nodepressure.ready": {onSelf, func(o model.Observation, _ string) bool {
		return o.Kind == "node.condition" && str(o.Payload, "type") == "Ready"
	}},

	"scheduling.pending":  {onSelf, kind("pod.state")},
	"scheduling.message":  {onSelf, event("FailedScheduling")},
	"scheduling.requests": {onSelf, kind("container.spec")},
	"scheduling.pvc":      {anywhere, kind("pvc.state")},

	"pvc.pending":         {onSelf, kind("pvc.state")},
	"pvc.request":         {onSelf, kind("pvc.state")},
	"pvc.provisioner":     {onSelf, kind("pvc.state")},
	"pvc.provisionerdown": {onSelf, kind("pvc.state")},
	"pvc.event":           {onSelf, quoted(kind("event.recorded"))},

	"service.noendpoints": {onSelf, kind("service.state")},
	"service.selector":    {onSelf, kind("service.state")},
	"service.mismatch":    {onSelf, kind("service.state")},
	"service.nomatch":     {onSelf, kind("service.state")},

	"hpa.atmax":   {onSelf, kind("hpa.state")},
	"hpa.scaling": {onSelf, kind("hpa.state")},

	"createblocked.refused":  {onSelf, createRefused},
	"createblocked.message":  {onSelf, createRefused},
	"createblocked.replicas": {onSelf, kind("deployment.state")},

	"nodenotready.condition": {onSelf, nodeDown},
	"nodenotready.message":   {onSelf, nodeDown},
	"nodenotready.waiting":   {anywhere, kind("scheduling.nodes")},
	"scheduling.nodedown":    {anywhere, nodeDown},
	"stuckrun.active":        {onSelf, kind("cronjob.state")},
	"stuckrun.skipped":       {onSelf, kind("cronjob.state")},
	"stuckrun.usual":         {onSelf, kind("cronjob.state")},
	"stuckrun.replaced":      {onSelf, kind("cronjob.state")},
	"stuckrun.policy":        {onSelf, kind("cronjob.state")},
	"stuckrun.log":           {onWorkload, kind("log.snippet")},
	"stuckrun.ended":         {onWorkload, kind("container.terminated")},
	"stuckrun.sidecar":       {onWorkload, kind("container.running")},
	"nodenotready.before":    {anywhere, kind("pod.state")},
	"nodepressure.before":    {anywhere, kind("pod.state")},
	"nodenotready.pods":      {anywhere, kind("pod.state")},
	"nodenotready.lease":     {onSelf, kind("node.state")},
	"nodenotready.event":     {onSelf, quoted(func(o model.Observation, _ string) bool { return NodeTrouble(o) })},

	"nodecordon.flag":      {onSelf, kind("node.state")},
	"nodecordon.pods":      {onSelf, kind("node.state")},
	"nodecordon.by":        {onSelf, kind("node.state")},
	"nodetaint.taint":      {onSelf, kind("node.state")},
	"nodetaint.effect":     {onSelf, kind("node.state")},
	"nodedevice.capacity":  {onSelf, kind("node.state")},
	"nodedevice.gone":      {onSelf, kind("node.state")},
	"nodedevice.plugin":    {onSelf, kind("node.state")},
	"nodedevice.asked":     {onSelf, kind("node.state")},
	"nodeoom.event":        {onSelf, event("SystemOOM")},
	"nodeoom.scope":        {onSelf, event("SystemOOM")},
	"nodepods.failing":     {onSelf, kind("node.pods")},
	"nodepods.elsewhere":   {onSelf, kind("node.pods")},
	"nodeversion.versions": {onSelf, kind("node.state")},
	"nodeversion.policy":   {onSelf, kind("node.state")},

	"loadbalancer.pending": {onSelf, kind("loadbalancer.state")},
	"loadbalancer.class":   {onSelf, kind("loadbalancer.state")},
	"loadbalancer.failure": {onSelf, quoted(kind("event.recorded"))},

	"volumeattach.event":   {onSelf, quoted(event("FailedAttachVolume", "FailedMapVolume", "FailedMount"))},
	"volumeattach.waiting": {onSelf, kind("pod.state")},
	"volumeattach.repeats": {onSelf, event("FailedAttachVolume", "FailedMapVolume", "FailedMount")},

	"sandbox.event":   {onSelf, quoted(event("FailedCreatePodSandBox", "NetworkNotReady"))},
	"sandbox.waiting": {onSelf, kind("pod.state")},
	"sandbox.repeats": {onSelf, event("FailedCreatePodSandBox", "NetworkNotReady")},

	"containerstart.state":    {onSelf, anyOf(waiting, crash)},
	"containerstart.message":  {onSelf, quoted(anyOf(waiting, crash))},
	"containerstart.restarts": {onSelf, hasRestarts},

	"job.failed":   {onSelf, kind("job.state")},
	"job.retrying": {onSelf, kind("job.state")},
	"job.pods":     {onSelf, kind("job.state")},
	"job.exit":     {onWorkload, crash},
	"job.log":      {onWorkload, kind("log.snippet")},
	"job.oom":      {onWorkload, oomKill},

	"netpolicy.policy": {onSelf, dependencyNamed},
	"netpolicy.calls":  {onSelf, dependencyNamed},
	"netpolicy.oom":    {onSelf, oomKill},
	"netpolicy.dns":    {onSelf, kind("network.dns")},
	"netpolicy.log":    {onSelf, anyOf(kind("log.snippet"), event("Unhealthy"))},

	"terminating.overdue":    {onSelf, kind("resource.terminating")},
	"terminating.conditions": {onSelf, kind("resource.terminating")},
	"terminating.finalizers": {onSelf, kind("resource.terminating")},
	"terminating.node":       {anywhere, nodeDown},

	"readinessgate.gate":       {onSelf, kind("pod.state")},
	"readinessgate.containers": {onSelf, kind("pod.state")},
	"suspended.flag":           {onSelf, kind("job.state", "cronjob.state")},
	"suspended.failed":         {onSelf, kind("job.state")},
	"suspended.queue":          {onSelf, kind("job.state")},
	"suspended.reason":         {onSelf, kind("job.state")},
	"suspended.deactivated":    {onSelf, kind("job.state")},
	"suspended.managedby":      {onSelf, kind("job.state")},
	"suspended.missing":        {onSelf, kind("job.state")},
	"suspended.misconfigured":  {onSelf, kind("job.state")},
	"suspended.toobig":         {onSelf, kind("job.state")},
	"suspended.controller":     {onSelf, kind("job.state")},
	"suspended.replicas":       {onSelf, kind("deployment.state", "workload.state")},
	"suspended.onpurpose":      {onSelf, kind("deployment.state", "workload.state")},
	"logcause.broken":          {onSelf, anyOf(kind("container.running", "pod.state"), waiting)},

	"rollout.pods":   {anywhere, anyOf(failing, kind("container.running", "container.waiting", "pod.state"))},
	"drain.pods":     {anywhere, anyOf(failing, kind("container.running", "container.waiting", "pod.state"))},
	"logcause.later": {onSelf, kind("log.snippet")},
	"logcause.oom":   {onSelf, kind("container.terminated")},

	"rollout.held":   {onSelf, kind("deployment.state", "workload.state")},
	"rollout.behind": {onSelf, kind("deployment.state", "workload.state")},

	"drain.budget":    {onSelf, kind("pdb.blocking")},
	"drain.node":      {onSelf, kind("pdb.blocking")},
	"drain.unhealthy": {onSelf, kind("pdb.blocking")},

	"drainoverlap.several": {onSelf, kind("pdb.overlap")},
	"drainoverlap.node":    {onSelf, kind("pdb.overlap")},
	"drainoverlap.pods":    {anywhere, anyOf(failing, kind("container.running", "container.waiting", "pod.state"))},

	"customresource.link":     {onSelf, kind("customresource.state")},
	"customresource.state":    {onSelf, kind("customresource.state")},
	"customresource.operator": {onSelf, kind("customresource.state")},
	"missingref.custom":       {onSelf, kind("customresource.state")},
	"probe.custom":            {onSelf, kind("customresource.state")},

	"failedupdate.state": {anywhere, updateNamed},
	"failedupdate.message": {anywhere, func(o model.Observation, _ string) bool {
		return brokenUpdate(o) && str(o.Payload, "message") != "" && o.Kind == "gitops.update"
	}},
	"failedupdate.source": {anywhere, func(o model.Observation, _ string) bool {
		return brokenUpdate(o) && o.Payload["context"] == true && o.Kind == "gitops.update"
	}},
	"failedupdate.applied": {onSelf, func(o model.Observation, _ string) bool {
		return o.Kind == "gitops.update" && o.Payload["context"] != true
	}},

	"logcause.line": {onSelf, kind("log.snippet")},

	"diskfull.line":        {onSelf, func(o model.Observation, _ string) bool { return SaysDiskFull(o) }},
	"diskfull.event":       {onSelf, func(o model.Observation, _ string) bool { return KubeletDiskFull(o) }},
	"diskfull.node":        {onSelf, func(o model.Observation, _ string) bool { return KubeletDiskFull(o) }},
	"diskfull.exit":        {onSelf, crash},
	"diskfull.broken":      {onSelf, anyOf(kind("container.running", "pod.state"), waiting)},
	"diskfull.later":       {onSelf, kind("log.snippet")},
	"diskfull.oom":         {onSelf, kind("container.terminated")},
	"diskfull.dbquota":     {onSelf, kind("log.snippet")},
	"diskfull.watches":     {onSelf, kind("log.snippet")},
	"diskfull.elsewhere":   {onSelf, kind("container.mounts", "log.snippet")},
	"diskfull.shm":         {onSelf, kind("container.mounts", "log.snippet")},
	"diskfull.rootfs":      {onSelf, kind("container.mounts")},
	"diskfull.claim":       {onSelf, kind("container.mounts")},
	"diskfull.memorydir":   {onSelf, kind("container.mounts")},
	"diskfull.nodedir":     {onSelf, kind("container.mounts")},
	"diskfull.othervolume": {onSelf, kind("container.mounts")},
	"diskfull.growable":    {anywhere, kind("claim.storage")},
	"diskfull.fixedsize":   {anywhere, kind("claim.storage")},
	"diskfull.usage":       {anywhere, kind("volume.usage")},
	"diskfull.roomy":       {anywhere, kind("volume.usage")},
	"logcause.exit":        {onSelf, crash},

	"crashloop.rollout": {onWorkload, kind("rollout.changed")},
	"probe.rollout":     {onWorkload, kind("rollout.changed")},
	"crashloop.port":    {onSelf, dependencyNamed},
	"probe.port":        {onSelf, dependencyNamed},
	"upstream.port":     {onSelf, dependencyNamed},
	"upstream.portcall": {onSelf, dependencyNamed},
	"upstream.scaled":   {onSelf, dependencyNamed},
	"probe.timeout":     {onSelf, kind("container.spec")},
	"probe.budget":      {onSelf, anyOf(kind("container.spec"), kind("log.snippet"))},

	"scheduling.unseen":  {onSelf, kind("scheduling.none")},
	"scheduling.nodes":   {onSelf, kind("scheduling.nodes")},
	"scheduling.scaleup": {onSelf, event("NotTriggerScaleUp")},

	"hpa.inactive": {onSelf, kind("hpa.state")},
	"hpa.replicas": {onSelf, kind("hpa.state")},
	"hpa.target":   {onSelf, kind("hpa.state")},
	"hpa.similar":  {onSelf, kind("hpa.state")},
	"hpa.pods":     {anywhere, anyOf(failing, kind("container.running"))},

	"service.scaled":       {onSelf, kind("service.state")},
	"service.onpurpose":    {onSelf, kind("service.state")},
	"service.idle":         {onSelf, kind("service.state")},
	"upstream.idle":        {onSelf, kind("dependency.state")},
	"upstream.onpurpose":   {onSelf, kind("dependency.state")},
	"serviceport.refused":  {onSelf, kind("service.state")},
	"serviceport.declared": {onSelf, kind("service.state")},
	"serviceport.probed":   {onSelf, kind("service.state")},
	"service.port":         {onSelf, kind("service.state")},

	"dns.events":  {anywhere, dnsEvent},
	"dns.coredns": {anywhere, coreDNS},
	"dns.lookup":  {onSelf, kind("log.snippet")},
	"dns.symptom": {onSelf, anyOf(crash, waiting, event("Unhealthy"), kind("log.snippet"))},
	"dns.oom":     {onSelf, oomKill},
}

// updateNamed matches the update that the label names.
func updateNamed(o model.Observation, label string) bool {
	return o.Kind == "gitops.update" && strings.Contains(label+",", " "+o.Resource.String()+",")
}

func evicted(o model.Observation, _ string) bool {
	return (o.Kind == "pod.state" || o.Kind == "pods.lost" || o.Kind == "event.recorded") && str(o.Payload, "reason") == "Evicted"
}

func createRefused(o model.Observation, _ string) bool {
	return ReplicaFailure(o) != nil || (o.Kind == "event.recorded" && str(o.Payload, "reason") == "FailedCreate")
}

func nodeDown(o model.Observation, _ string) bool { return NodeDown(o) }

func coreDNS(o model.Observation, _ string) bool {
	return o.Kind == "dns.state" || o.Kind == "deployment.state" && (strings.Contains(o.Resource.Name, "coredns") || strings.Contains(o.Resource.Name, "kube-dns"))
}

func dnsEvent(o model.Observation, _ string) bool {
	if o.Kind != "event.recorded" {
		return false
	}
	return DNSFlavored(o)
}

// Trace fills in which facts each piece of evidence was read from, so a reader
// can go from a line of the score to the raw data. Evidence without a match
// keeps an empty list. Nothing is guessed.
func Trace(evidence []model.Evidence, hypotheses []model.Hypothesis, obs []model.Observation) {
	labels := map[string]string{}
	for _, h := range hypotheses {
		if h.Score == nil {
			continue
		}
		for _, l := range h.Score.Lines {
			labels[l.EvidenceID] = l.Label
		}
	}
	managed := map[string][]string{} // GitOps object → the workloads it manages
	for _, o := range obs {
		if o.Kind == "gitops.state" && str(o.Payload, "match") != "" {
			managed[o.Resource.Name] = append(managed[o.Resource.Name], PayloadStrings(o.Payload, "workloads")...)
		}
	}
	for i := range evidence {
		e := &evidence[i]
		first, last := strings.Index(e.ID, "."), strings.LastIndex(e.ID, ".")
		if first < 0 || first == last {
			continue
		}
		rule, ok := traceRules[e.ID[:first]+e.ID[last:]]
		if !ok {
			continue
		}
		name, label := e.ID[first+1:last], labels[e.ID]
		if label == "" {
			label = e.Claim
		}
		e.Facts = nil
		for _, o := range obs {
			covered := rule.scope.covers(name, o.Resource.Name) || rule.scope == onWorkload && contains(managed[name], o.Resource.Name)
			if covered && rule.match(o, label) {
				e.Facts = append(e.Facts, o.ID)
			}
		}
		if len(e.Facts) > 0 && e.Observation == "" {
			e.Observation = e.Facts[0]
		}
	}
}

func (s scope) covers(name, resource string) bool {
	switch s {
	case anywhere:
		return true
	case onWorkload:
		return strings.Contains(resource, name) || strings.Contains(name, resource)
	}
	return name == resource
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// dnsMarkers are kubelet/event strings that indicate a DNS-resolution
// problem rather than an application bug.
var dnsMarkers = []string{
	"failedtocreatepodsandbox",
	"network is not ready",
	"no such host",
	"nameserver",
	"coredns",
	"kube-dns",
	"dns lookup",
	"dns resolution",
	"dnsconfig",
	"resolv.conf",
}

// DNSFlavored reports whether a fact is about name resolution. A normal event is
// none, even when it names CoreDNS: that is how CoreDNS itself starts.
func DNSFlavored(o model.Observation) bool {
	if str(o.Payload, "type") == "Normal" {
		return false
	}
	hay := strings.ToLower(o.Kind + " " + str(o.Payload, "reason") + " " + str(o.Payload, "message"))
	for _, m := range dnsMarkers {
		if strings.Contains(hay, m) {
			return true
		}
	}
	return false
}

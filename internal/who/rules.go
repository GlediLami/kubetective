package who

import (
	"regexp"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// rule is what one category of causes says about who has to act.
type rule struct {
	side model.Side // the answer when decide is nil, and the usual one otherwise
	why  string     // the reason behind that side
	// needs are reads that can change the answer. When one was refused, the
	// answer is unclear.
	needs []string
	// symptom marks what a deeper cause looks like from outside. It does not
	// compete with a cause of another category.
	symptom bool
	// control says that a problem of the control plane can look like this.
	control bool
	// decide looks at the facts, for a category that has several owners.
	decide func(*view) answer
}

// rules is the only place that maps categories to sides. A test fails when a
// category of internal/model is missing here.
var rules = map[model.HypothesisCategory]rule{
	// The application, its image and its own configuration.
	model.CatMemory:         {side: model.SideWorkload, why: "A container that goes over its own memory limit needs less memory or a higher limit.", decide: memory},
	model.CatCrashLoop:      {side: model.SideWorkload, why: "The process ends by itself.", symptom: true, decide: crash},
	model.CatJob:            {side: model.SideWorkload, why: "The process of the Job ends with an error.", symptom: true, decide: job},
	model.CatConfig:         {side: model.SideWorkload, why: "A change of this workload came before the failure."},
	model.CatImage:          {side: model.SideWorkload, why: "The image name and the pull secret belong to the workload. The registry does not.", decide: image},
	model.CatContainerStart: {side: model.SideWorkload, why: "The command, the user and the CPU architecture come from the image and the pod spec.", decide: start},
	model.CatProbe:          {side: model.SideWorkload, why: "The probe and the endpoint it asks belong to the workload.", needs: []string{"services", "endpoints", "networkpolicies"}, symptom: true, decide: probe},
	model.CatCPU:            {side: model.SideWorkload, why: "The CPU limit is part of the workload.", decide: cpu},
	model.CatMissingSecret:  {side: model.SideWorkload, why: "The pod names a Secret that is not there.", decide: missingRef},
	model.CatMissingConfig:  {side: model.SideWorkload, why: "The pod names a ConfigMap or a key that is not there.", decide: missingRef},
	model.CatService:        {side: model.SideWorkload, why: "The selector and the ports of a Service belong to the application.", decide: service},
	model.CatScaledDown:     {side: model.SideWorkload, why: "Somebody set the replicas of the workload to 0.", decide: scaledDown},
	model.CatRollout:        {side: model.SideWorkload, why: "The rollout settings are part of the workload.", decide: rollout},
	model.CatStorage:        {side: model.SideWorkload, why: "The pod wrote more than its own storage limit.", decide: storage},
	model.CatHPA:            {side: model.SideWorkload, why: "The owner of the autoscaler sets its maximum.", symptom: true},
	model.CatUpstream:       {side: model.SideWorkload, why: "The owner of the service that is down has to act.", decide: upstream},

	// Rules that somebody set in the cluster.
	model.CatNetPolicy:     {side: model.SideSetup, why: "A NetworkPolicy blocks the traffic.", decide: netPolicy},
	model.CatCreateBlocked: {side: model.SideSetup, why: "A rule of the cluster refuses the pods.", control: true, decide: createBlocked},
	model.CatDrain:         {side: model.SideSetup, why: "A PodDisruptionBudget allows no eviction, so the drain waits.", decide: drain},
	model.CatPermission:    {side: model.SideSetup, why: "RBAC does not give the ServiceAccount this right."},
	model.CatSuspended:     {side: model.SideWorkload, why: "Somebody suspended the Job. A queue belongs to the cluster setup.", decide: suspended},
	model.CatRouting:       {side: model.SideWorkload, why: "The backend of a route belongs to the application. The class and the controller do not.", decide: routing},

	// What the cluster itself has to provide.
	model.CatNodeDown:     {side: model.SidePlatform, why: "The node does not answer.", control: true, decide: nodeDown},
	model.CatNodeUnusable: {side: model.SidePlatform, why: "The state of a node belongs to whoever runs the cluster.", decide: nodeUnusable},
	model.CatNetwork:      {side: model.SidePlatform, why: "The node cannot give the pod a network.", decide: network},
	model.CatDNS:          {side: model.SidePlatform, why: "The cluster DNS has no ready pods.", decide: dns},
	model.CatLoadBalancer: {side: model.SidePlatform, why: "The load balancer controller reports an error.", control: true, decide: loadBalancer},

	// Facts that do not name one owner.
	model.CatScheduling:     {side: model.SideUnclear, why: "The pod can ask for too much, and the cluster can have too little.", symptom: true, decide: scheduling},
	model.CatNode:           {side: model.SideUnclear, why: "The node runs out of something. It can be too small, or a pod on it can use too much.", decide: node},
	model.CatPVC:            {side: model.SideUnclear, why: "The claim can ask for the wrong storage, or the cluster can lack it.", control: true, decide: claim},
	model.CatVolumeAttach:   {side: model.SideUnclear, why: "The node cannot use the volume. The storage system, the old node or the update strategy of the workload can cause that.", control: true},
	model.CatInit:           {side: model.SideUnclear, why: "The init container still runs. What it waits for was not recorded.", symptom: true},
	model.CatCertificate:    {side: model.SideUnclear, why: "The certificate can name the wrong issuer, or the issuer can be missing or broken.", decide: ofCertificate},
	model.CatCustomResource: {side: model.SideUnclear, why: "The custom resource is not ready. Its own settings or its operator can be the reason.", control: true},
	model.CatReadinessGate:  {side: model.SideUnclear, why: "The controller that sets the readiness gate did not set it. Who runs that controller was not recorded.", control: true},
	model.CatTerminating:    {side: model.SideUnclear, why: "The deletion waits for something. Who runs the controller for it was not recorded.", control: true, decide: terminating},
	model.CatAutoscaling:    {side: model.SideUnclear, why: "The autoscaler gets no metric. The metric can be wrong, or nothing serves it.", control: true, decide: autoscaling},
	model.CatGPU:            {side: model.SideUnclear, why: "The program can ask for too much, and the GPU can be shared or have the wrong driver.", decide: gpu},
	model.CatFailedUpdate:   {side: model.SideUnclear, why: "The message of the controller does not say who has to act.", decide: failedUpdate},
	model.CatUpdateWaiting:  {side: model.SideUnclear, why: "The update waits for another one. Look at that one first.", decide: updateWaiting},
	model.CatCustom:         {side: model.SideUnclear, why: "The rule does not say who has to act.", decide: customRule},
	model.CatUnknown:        {side: model.SideUnclear, why: "The cause is not known."},
}

// regression looks at the other causes and so reads the table itself.
func init() {
	r := rules[model.CatConfig]
	r.decide = regression
	rules[model.CatConfig] = r
}

func memory(v *view) answer {
	if limit := after(v.labels["limit"], "configured: "); limit != "" {
		return workload("The container went over its own memory limit of %s.", limit)
	}
	return unclear("The container was killed for memory, and no memory limit was recorded. The node can be short of memory too.")
}

// ofTheSpec answers when the log names a setting of the pod.
func ofTheSpec(v *view) (answer, bool) {
	f, ok := FaultOf(v.res, v.h)
	if !ok {
		return answer{}, false
	}
	obs, owner := v.res.Observations, analyze.Workload(v.res.Observations, v.at)
	switch {
	case f.Name != "" && analyze.InjectedRef(obs, v.at, f.Kind, f.Name):
		return setup("%s does not ask for the %s %s. Something in the cluster adds it to the pods.", owner, f.Kind, f.Name), true
	case f.Key == "readonly" && f.Name == "":
		if i, ok := analyze.Injected(obs, v.at, f.Container, "readOnlyRootFilesystem"); ok {
			return fromInjection(i, owner), true
		}
	}
	return workload("%s.", f.Claim), true
}

// FaultOf is the setting of the pod that the log behind a cause names. The evidence of
// the cause has to hold it.
func FaultOf(res *api.InvestigationResult, h *model.Hypothesis) (analyze.SpecFault, bool) {
	v := look(res, h)
	for pod, f := range analyze.SpecFaults(res.Observations) {
		if v.has(f.Key) && (pod == v.at.String() || h.Category == model.CatJob && strings.Contains(pod, "/"+v.at.Name+"-")) {
			return f, true
		}
	}
	return analyze.SpecFault{}, false
}

func crash(v *view) answer {
	if a, ok := ofTheSpec(v); ok {
		return a
	}
	if k := analyze.KilledFromOutside(v.res.Observations)[v.at.String()]; v.has("killed") && k.Why != "" {
		return platform("%s.", k.Why)
	}
	if v.has("killed") {
		return unclear("Something outside of the container most likely kills the process. The node shows what, and the API does not.")
	}
	return ended(v, exitCode(v), v.about("log.snippet"))
}

var stillRE = regexp.MustCompile(`^container (\S+) still runs$`)

func job(v *view) answer {
	if a, ok := ofTheSpec(v); ok {
		return a
	}
	switch {
	case v.has("sidecar"):
		m := stillRE.FindStringSubmatch(v.labels["sidecar"])
		for _, o := range v.res.Observations {
			if m == nil || o.Kind != "container.running" || o.Payload["container"] != m[1] {
				continue
			}
			if i, ok := analyze.Injected(v.res.Observations, o.Resource, m[1]); ok {
				return fromInjection(i, analyze.Workload(v.res.Observations, o.Resource))
			}
		}
		return workload("The work is done, and a sidecar of the Job itself keeps its pod alive.")
	case v.has("active"):
		return unclear("An earlier run does not end. What it waits for was not recorded.")
	case v.has("replaced"):
		return unclear("No run is fast enough for the schedule. The runs can be too slow, or something that they wait for.")
	}
	if strings.Contains(v.h.Claim, "activeDeadlineSeconds") {
		return unclear("The Job did not finish in the time that its own activeDeadlineSeconds allows. What took so long was not recorded.")
	}
	var logs []model.Observation
	for _, o := range v.res.Observations {
		if o.Kind == "log.snippet" && o.Resource.Namespace == v.at.Namespace && strings.HasPrefix(o.Resource.Name, v.at.Name) {
			logs = append(logs, o)
		}
	}
	return ended(v, after(v.labels["exit"], "exit code "), logs)
}

// ended decides for a process that came to an end. Only its own words, its exit
// code or a version of it that works can blame it.
func ended(v *view, code string, logs []model.Observation) answer {
	line, own, outside := lastWords(logs)
	switch {
	case outside:
		return unclear("The log names something outside of the process, such as a connection. What is behind it was not recorded.")
	case v.has("probekill"):
		return unclear("The kubelet killed the process after failed probes. It did not end by itself.")
	case own:
		return workload("The process ends by itself, and its log says: %q.", analyze.Short(line, 100))
	case code == "126" || code == "127":
		return workload("Exit code %s means that the command cannot be run in this image.", code)
	case line != "":
		return unclear("The process ends, and its log does not say if the reason is in the process or outside of it: %q.", analyze.Short(line, 100))
	case code == "0":
		return workload("The process ends without an error, and its container has to keep running.")
	case v.has("rollout") && analyze.OtherVersionWorks(v.res.Observations, v.at):
		return workload("It began with the last rollout, which changed %s. A pod of the other version works.", after(v.labels["rollout"], "changed "))
	case code == "":
		return unclear("The process ends, and neither an exit code nor a log line says why.")
	}
	return unclear("The process ends with exit code %s, and no log line says why.", code)
}

var codesRE = regexp.MustCompile(`\[(\d+)`)

func exitCode(v *view) string {
	if m := codesRE.FindStringSubmatch(v.labels["exit"]); m != nil {
		return m[1]
	}
	return ""
}

// DeployRE reads the label of a deploy that the workload itself shows: a broken pod
// runs a version that was made during it.
var DeployRE = regexp.MustCompile(`^(.+) deployed (a change|a new revision|revision \S+ or an earlier one with the same manifests|revision (\S+)) .+ before the failure$`)

func regression(v *view) answer {
	commit, _, _ := strings.Cut(v.labels["commit"], ":")
	switch {
	case v.has("unrelated") || v.has("old") || v.has("earlier") || v.has("upstream") || v.has("nodepressure"):
		return unclear("A change came first, but other facts say that it is not the cause.")
	case v.has("diff"):
		return workload("%s changed the setting that failed.", sentenceStart(commit))
	case DeployRE.MatchString(v.labels["gitops"]):
		m := DeployRE.FindStringSubmatch(v.labels["gitops"])
		if symptomOf(v).side != model.SideWorkload && !analyze.OtherVersionWorks(v.res.Observations, v.at) {
			return unclear("%s deployed %s, and the broken pods run a version from that deploy. What in it breaks them was not seen.", m[1], m[2])
		}
		return workload("%s deployed %s, and the broken pods run a version from that deploy.", m[1], m[2])
	case v.has("hint"):
		return unclear("%s. Nothing shows that this came right before the failure.", sentenceStart(v.labels["hint"]))
	case commit == "":
		return unclear("A change came before the failure. What it changed was not seen.")
	case !v.has("symptom"):
		return unclear("%s is near in time. Nothing else links it to the failure.", sentenceStart(commit))
	}
	if kind := v.unread("services", "endpoints"); kind != "" {
		return unclear("KubeTective could not read %s, and that can change the answer.", kind)
	}
	// Time alone is no proof, so the failure itself has to point at the workload.
	if s := symptomOf(v); s.side == model.SideWorkload && s.resource == "" {
		return workload("%s It came after %s.", s.reason, commit)
	}
	return unclear("The failure came after %s. Time is the only link, and that is no proof.", commit)
}

// symptomOf decides for the strongest cause that is no change.
func symptomOf(v *view) answer {
	var best *model.Hypothesis
	for i := range v.res.Hypotheses {
		h := &v.res.Hypotheses[i]
		if h.Category == model.CatConfig || h.Score == nil || h.Score.Margin <= 0 || contradicted(h) {
			continue
		}
		if best == nil || h.Score.Margin > best.Score.Margin {
			best = h
		}
	}
	if best == nil {
		return answer{side: model.SideUnclear}
	}
	return decide(look(v.res, best))
}

func image(v *view) answer {
	secrets, known := analyze.PullSecrets(v.res.Observations, v.at)
	return pull(&analyze.Pull{Problem: analyze.PullProblem(v.messages() + "\n" + v.h.Claim), Secrets: secrets, Known: known})
}

func pull(p *analyze.Pull) answer {
	switch p.Problem {
	case "never":
		return workload("The pull policy is Never, and the image is not on the node.")
	case "signature":
		return unclear("The signature check refuses the image. The image or the policy of the node can be wrong.")
	case "registry":
		return unclear("The registry did not give a normal answer. The image itself can be fine.")
	case "name":
		return workload("The name of the image is not valid.")
	case "missing":
		return workload("The registry answers, and it does not have the image.")
	case "refused":
		switch {
		case len(p.Secrets) > 0:
			return workload("The registry refuses the pull. The image name or the pull secret %s is wrong.", strings.Join(p.Secrets, ", "))
		case p.Known:
			return unclear("The registry refuses the pull, and the pod has no pull secret. The image name can be wrong, or the login of the node.")
		}
		return unclear("The registry refuses the pull. Whether the pod has a pull secret was not recorded, so it can be the login of the node.")
	}
	return unclear("The image cannot be pulled, and the reason was not recorded.")
}

func start(v *view) answer {
	if strings.Contains(v.h.Claim, "exec format error") {
		return workload("The image was built for another CPU architecture.")
	}
	return refusedStart(v.messages())
}

// refusedStart decides for a container that the runtime does not start, on the pod
// itself and behind a service.
func refusedStart(message string) answer {
	why, own := analyze.StartProblem(message)
	switch {
	case !own && why == "":
		return unclear("The container runtime reports an error that no rule knows.")
	case !own || outsideRE.MatchString(message):
		return unclear("%s. The node or the volume can be the reason too.", sentenceStart(why))
	}
	return workload("%s.", sentenceStart(why))
}

var probeNetRE = regexp.MustCompile(`(?i)i/o timeout|no route to host|unreachable|no such host`)

var statusRE = regexp.MustCompile(`statuscode: (\d)`)

func probe(v *view) answer {
	text, status := v.messages(), ""
	if m := statusRE.FindStringSubmatch(text); m != nil {
		status = m[1]
	}
	_, _, outside := lastWords(v.about("log.snippet"))
	switch node := v.badNode(); {
	case node != "":
		return unclear("The probe fails, and %s. Look at the node first.", node)
	case probeNetRE.MatchString(text):
		return unclear("The probe gets no answer from the network. The application, a policy or the network of the node can cause that.")
	case outside:
		return unclear("The probe fails, and the log names something outside of the process. What is behind it was not recorded.")
	case v.has("budget"):
		return workload("The application needs longer to start than its own probe allows.")
	case analyze.TimedOut(text) && onlyItsProbe(v):
		return workload("The last rollout changed nothing but its probes, and since then the probe gets no answer in time.")
	case analyze.TimedOut(text):
		return unclear("The probe gets no answer in time. The application can be slow, or its node, or something that it waits for.")
	case status == "5":
		return unclear("The application answers its own probe with an error of its own. It can mean the application, or something that it needs.")
	case status != "":
		return workload("The application answers its own probe with an error, because it does not know or does not allow the request.")
	case strings.Contains(text, "connection refused"):
		return workload("Nothing listens at the port that the probe asks.")
	}
	return unclear("The probe fails, and its message does not say why.")
}

// onlyItsProbe reports that the last rollout changed the probe that kills, and nothing else.
func onlyItsProbe(v *view) bool {
	key := v.at.String()
	probe, ok := analyze.NewVersion(v.res.Observations)[key].OnlyProbes()
	return ok && v.has("rollout") && probe != "" && probe == analyze.LastProbeKills(v.res.Observations)[key].Probe
}

func cpu(v *view) answer {
	if node := v.badNode(); node != "" {
		return unclear("The probes time out, and %s. Look at the node first.", node)
	}
	return workload("The workload has a CPU limit of %s, and its probes time out.", after(v.labels["limit"], "limit is "))
}

var missingRE = regexp.MustCompile(`^Missing (?:key "([^"]+)" in )?(\w+) "([^"]+)"`)

func missingRef(v *view) answer {
	m := missingRE.FindStringSubmatch(v.h.Claim)
	if m == nil {
		return unclear("The pod waits for an object that was not recorded.")
	}
	if m[1] != "" {
		return workload("The %s key %s is missing in %s.", m[2], m[1], m[3])
	}
	// An operator can be the one that should create it.
	for _, g := range v.res.EvidenceGaps {
		if g.Category == "custom-resources-unread" {
			return unclear("The %s %s is missing. An operator can be the one that creates it, and its resources could not be read.", m[2], m[3])
		}
	}
	return workload("The pod names the %s %s, and it does not exist.", m[2], m[3])
}

func service(v *view) answer {
	switch {
	case v.has("port"):
		return workload("The Service names a port that no container of its pods has.")
	case strings.HasPrefix(v.h.ID, "serviceport."):
		return workload("The Service and the application do not agree on the port.")
	case v.has("nomatch"):
		return workload("No pod in the namespace has the labels that the Service selects.")
	}
	return unclear("The Service has no ready endpoints although pods run. Why was not recorded.")
}

// watchdog is the part of Gardener that scales the control plane of a cluster down
// while its nodes do not reach the API server.
const watchdog = "dependency-watchdog"

func scaledDown(v *view) answer {
	why := v.labels["onpurpose"]
	switch {
	case v.has("idle"):
		return unclear("KEDA scaled it to 0, because none of its triggers is active. That is normal when there is no work.")
	case strings.HasPrefix(why, watchdog):
		return platform(watchdog + " scaled it down, because nodes do not renew their leases at the API server.")
	case why != "":
		tool, _, _ := strings.Cut(why, " ")
		return unclear("%s scaled it down on purpose. Who set that up was not recorded.", tool)
	}
	return workload("The workload has 0 replicas, and no controller left a mark that says it did that.")
}

func rollout(v *view) answer {
	return workload("The workload itself holds the rollout back: %s.", v.labels["held"])
}

func node(v *view) answer {
	if quote, big := analyze.BigConsumer(v.messages()); big {
		return workload("The kubelet names it as the one that used much more than it asked for: %s.", quote)
	}
	return answer{side: model.SideUnclear}
}

func storage(v *view) answer {
	if strings.HasPrefix(v.h.ID, "diskfull.") {
		return diskFull(v)
	}
	if !v.has("limit") {
		return unclear("The kubelet evicted the pod, and the reason was not recorded.")
	}
	return workload("The pod wrote more than its own storage limit allows.")
}

// diskFull names a side only when the pod itself sets the size.
func diskFull(v *view) answer {
	switch {
	case strings.Contains(v.labels["memorydir"], "no sizeLimit"):
		return unclear("The volume has no size of its own. The memory limit of the pod or the memory of the node bounds it.")
	case v.has("memorydir"):
		return workload("The pod sets the sizeLimit of this volume, and the volume is full.")
	case v.has("shm"):
		return workload("The pod mounts nothing at /dev/shm, so it has the default size.")
	case v.has("fixedsize"):
		return unclear("The owner can free space. Only whoever runs the storage can let the claim grow.")
	case v.has("claim"):
		return unclear("The claim can be too small, or the application can keep more than it should.")
	case v.has("dbquota"):
		return unclear("The database can need compaction, or its limit can be too low. Who runs it was not recorded.")
	case v.has("watches"):
		return unclear("Any pod on the node can use up the watches, and the node sets the limit.")
	case v.has("elsewhere"):
		return unclear("The database server is somewhere else. Who runs it was not recorded.")
	case v.has("nodedir"), v.has("rootfs"), v.has("node"):
		return unclear("This pod or any other one on the node can have filled the disk.")
	}
	return unclear("The log does not say which volume is full.")
}

var serviceRE = regexp.MustCompile(`service (\S+?)[,.]? (?:has no ready endpoints|does not exist|, which)`)

// down finds the service behind an upstream cause and what is known about it.
func down(v *view) (string, analyze.Dependency) {
	m := serviceRE.FindStringSubmatch(v.h.Claim)
	if m == nil {
		return "", analyze.Dependency{}
	}
	for _, d := range analyze.DeadDependencies(v.res.Observations)[v.at.String()] {
		if d.Service == m[1] {
			return m[1], d
		}
	}
	return m[1], analyze.Dependency{}
}

// Upstream is the service to look at first, or false when the hypothesis names
// none. It says where the problem is, also when its owner does not have to act.
func Upstream(res *api.InvestigationResult, h *model.Hypothesis) (model.ResourceRef, bool) {
	v := look(res, h)
	name, d := down(v)
	if h.Category != model.CatUpstream || name == "" || strings.Contains(h.Claim, "does not exist") && !d.RootMissing {
		return model.ResourceRef{}, false
	}
	ns := d.Namespace
	if d.RootService != "" && !d.RootMissing {
		name, ns = d.RootService, d.RootNamespace
	}
	if ns == "" {
		ns = v.at.Namespace
	}
	return model.ResourceRef{Kind: "service", Namespace: ns, Name: name}, true
}

func upstream(v *view) answer {
	if _, ok := analyze.RefusedLogin(v.res.Observations, v.at); ok && v.has("call") {
		return unclear("The other side answers and refuses the password. It can be wrong here or there.")
	}
	switch {
	case v.has("call"):
		u := analyze.UnreachedCalls(v.res.Observations)[v.at.String()]
		switch {
		case u.Lookup:
			return unclear("The log names a host that cannot be resolved, and the cluster DNS was not seen to be down. The name can be wrong, or its owner took it away.")
		case u.Outside():
			return unclear("The connection goes to an address outside of the cluster. The other side, the way to it or the address itself can be the reason.")
		}
		return unclear("The log names a connection that fails. The other side, the network or the address itself can be the reason.")
	case v.has("noanswer"):
		return unclear("The probe asks another address and gets no answer. What is behind it was not recorded.")
	case v.has("port"):
		return workload("This workload calls a port that does not exist: %s.", v.labels["port"])
	}
	name, d := down(v)
	switch {
	case name == "":
		return unclear("A service that this workload calls is down. Which one was not recorded.")
	case strings.Contains(v.h.Claim, "does not exist") && !d.RootMissing:
		if d.Namespace != "" && d.Namespace != v.at.Namespace {
			return unclear("The service %s does not exist in the namespace %s. The name can be wrong here, or it is missing there.", name, d.Namespace)
		}
		return workload("The service %s does not exist. It was never deployed, or this workload has the wrong name.", name)
	case d.Idle:
		return unclear("The service %s is down because KEDA scaled it to 0. None of its triggers is active, and that is normal without work.", name)
	case strings.HasPrefix(d.OnPurpose, watchdog):
		return platform("The service %s is down because %s scaled it to 0. Nodes do not renew their leases at the API server.", name, watchdog)
	case d.OnPurpose != "":
		tool, _, _ := strings.Cut(d.OnPurpose, " ")
		return unclear("The service %s is down because %s scaled it to 0 on purpose.", name, tool)
	}
	fact := ""
	switch {
	case d.ScaledToZero != "":
		fact = d.ScaledToZero + " behind it is scaled to 0."
	case d.RootMissing && d.RootNamespace != d.Namespace:
		return unclear("The service %s is down. It waits for the service %s in the namespace %s, which does not exist.", name, d.RootService, d.RootNamespace)
	case d.RootMissing:
		fact = "It waits for the service " + d.RootService + ", which does not exist."
	default:
		pod, why := d.FailingPod, failing(d.FailingReason, d.FailingMessage, d.Pull)
		if d.RootService != "" {
			name, pod, why = d.RootService, d.RootPod, failing(d.RootReason, d.RootMessage, d.RootPull)
		}
		if pod == "" {
			return unclear("The service %s is down, and no broken pod was seen behind it.", name)
		}
		if why.side != model.SideWorkload {
			return unclear("The service %s is down, because its pod %s is not ready. %s", name, pod, why.reason)
		}
		fact = "Its pod " + pod + " is not ready. " + why.reason
	}
	a := workload("The service %s is down, and this workload needs it. %s", name, fact)
	if at, ok := Upstream(v.res, v.h); ok {
		a.resource = at.String()
	}
	return a
}

// failing decides for a pod behind a service with the rules that decide for the pod
// itself. What those rules need and nobody read here stays open.
func failing(reason, message string, image *analyze.Pull) answer {
	switch {
	case image != nil:
		return pull(image)
	case message != "":
		return refusedStart(message)
	}
	if reason == "" {
		return unclear("Why it is not ready was not looked at.")
	}
	return unclear("Its state is %s, and the reason for that was not looked at.", reason)
}

func netPolicy(v *view) answer {
	if l := v.labels["dns"]; l != "" {
		return setup("The %s.", l)
	}
	return setup("The %s.", v.labels["policy"])
}

func createBlocked(v *view) answer {
	_, why, _ := strings.Cut(v.h.Claim, "cannot be created: ")
	switch {
	case strings.HasPrefix(why, "the service account"):
		return workload("%s.", sentenceStart(why))
	case strings.HasPrefix(why, "the priority class"):
		return unclear("%s. The pod can have the wrong name, or the cluster lacks the class.", sentenceStart(why))
	case strings.HasPrefix(why, "the admission webhook") && strings.Contains(why, "does not answer"):
		why, _, _ = strings.Cut(why, ": ")
		return setup("%s. Whoever runs the webhook has to repair it.", sentenceStart(why))
	case strings.HasPrefix(why, "the quota"), strings.HasPrefix(why, "the admission "), strings.HasPrefix(why, "the pod "):
		why, _, _ = strings.Cut(why, " (")
		if strings.HasPrefix(why, "the pod is outside") {
			why, _, _ = strings.Cut(why, ": ")
		}
		return setup("%s. The rule has to change, or the pod has to fit it.", sentenceStart(why))
	}
	return unclear("The API server refuses the pods with a message that no rule knows.")
}

func drain(v *view) answer {
	if v.has("several") && strings.HasPrefix(v.at.Namespace, "kube-") {
		return unclear("The budgets are in a namespace of Kubernetes. The platform or an add-on can own them.")
	} else if v.has("several") {
		return workload("The budgets belong to the workload, and only one of them may select its pods.")
	}
	if v.has("unhealthy") {
		return unclear("The budget has no room because some of its pods are not healthy. Look at those pods first.")
	}
	if strings.Contains(v.h.Claim, "another budget selects") {
		return workload("The budgets belong to the workload, and only one of them may select its pods.")
	} else if strings.Contains(v.h.Claim, "has not counted its pods") || strings.Contains(v.h.Claim, "still counts pods") {
		return platform("The disruption controller of kube-controller-manager does not count the pods of PodDisruptionBudget %s.", v.at.Name)
	}
	return setup("The PodDisruptionBudget %s allows no eviction, so the drain cannot finish.", v.at.Name)
}

func claim(v *view) answer {
	if v.has("provisionerdown") {
		return platform("%s.", v.labels["provisionerdown"])
	}
	return answer{side: model.SideUnclear}
}

func suspended(v *view) answer {
	switch {
	case v.has("toobig"):
		return workload("The Job asks for more than its whole Kueue queue can give, so it does not fit even when the queue is empty.")
	case v.has("missing") && strings.Contains(v.labels["reason"], "ClusterQueue "):
		return setup("The Kueue queue of the Job points to a ClusterQueue that does not exist.")
	case v.has("missing"):
		return unclear("The Job names a Kueue queue that does not exist. The name can be wrong, or nobody created the queue.")
	case v.has("misconfigured"):
		return unclear("Kueue cannot admit the Job with these settings. The Job or its queue can be wrong.")
	case v.has("queue") && v.has("reason") && !v.has("deactivated") && strings.Contains(v.labels["reason"], "quota"):
		return setup("The Job waits in a Kueue queue, and the queue has no free quota.")
	case v.has("controller"):
		return unclear("%s holds the Job back. Why was not recorded.", after(v.labels["controller"], "its controller is "))
	case v.has("queue") || v.has("managedby"):
		return unclear("A controller holds the Job back. Who set that up was not recorded.")
	}
	return workload("spec.suspend of the Job is true, and no controller left a mark that says it did that.")
}

func routing(v *view) answer {
	switch {
	case v.has("backend"):
		return withNeeds(v, workload("%s.", sentenceStart(v.labels["backend"])), "services")
	case v.has("port"):
		return withNeeds(v, workload("%s.", sentenceStart(v.labels["port"])), "services")
	case v.has("gateway"):
		return unclear("The route names a Gateway that does not exist. The name can be wrong, or the Gateway is missing.")
	case v.has("class"):
		return unclear("No controller handles the ingress class. The class can be wrong, or the controller is missing.")
	}
	return unclear("The route or its gateway is not accepted. The route, the gateway or the controller can be the reason.")
}

func withNeeds(v *view, a answer, kinds ...string) answer {
	if kind := v.unread(kinds...); kind != "" {
		return unclear("KubeTective could not read %s, and that can change the answer.", kind)
	}
	return a
}

func network(v *view) answer {
	text := strings.ToLower(v.messages())
	if strings.Contains(text, "networkattachmentdefinition") || strings.Contains(text, "network-attachment-definition") || strings.Contains(text, "runtimeclass") || strings.Contains(text, "runtime handler") {
		return unclear("The pod asks for a network or a runtime by name, and the node cannot provide it.")
	}
	switch {
	case strings.Contains(v.h.Claim, "no free IP"):
		return platform("The network of the cluster has no free IP address.")
	case strings.Contains(v.h.Claim, "network plugin"):
		return platform("The network plugin (CNI) fails on the node of the pod.")
	}
	return unclear("The node cannot create the sandbox of the pod, and the message names no reason.")
}

func dns(v *view) answer {
	if strings.HasPrefix(v.h.ID, "hostdns.") {
		return workload("The pod spec sets hostNetwork without the dnsPolicy that goes with it.")
	}
	if v.has("coredns") {
		return platform("The cluster DNS has no ready pods.")
	}
	return unclear("Names cannot be resolved, and the cluster DNS was not seen to be down. The name can be wrong too.")
}

func loadBalancer(v *view) answer {
	if v.has("failure") {
		return platform("The load balancer controller reports an error.")
	}
	return unclear("The Service has no external address, and no controller said why.")
}

// OfTheNode reports a taint that stands for a problem of the node, or for a node
// that is not set up yet. Nobody should tolerate it to get a pod placed.
func OfTheNode(taint string) bool {
	return strings.HasPrefix(taint, "node.kubernetes.io/") || strings.HasPrefix(taint, "node.cloudprovider.kubernetes.io/") || strings.Contains(taint, "agent-not-ready")
}

var autoscalerRE = regexp.MustCompile(`(?i)autoscaler|scale-up|nodepool|nodeclaim`)

// ofTheAutoscaler reports an event of the cluster autoscaler or of Karpenter. With
// one of them, the largest node of now is not the largest that there can be.
func ofTheAutoscaler(o model.Observation) bool {
	reason, _ := o.Payload["reason"].(string)
	message, _ := o.Payload["message"].(string)
	return strings.HasSuffix(reason, "ScaleUp") || autoscalerRE.MatchString(message)
}

func scheduling(v *view) answer {
	if u, ok := analyze.UnseenPod(v.res.Observations, v.at); ok {
		if u.Own {
			return unclear("The pod asks for the scheduler %s. Either that one does not run, or the name in the pod is wrong.", u.Scheduler)
		}
		return platform("Placing pods is the work of the control plane, and its scheduler has not looked at this pod.")
	}
	placed := v.about("scheduling.nodes")
	if len(placed) == 0 {
		if v.schedulerSays() == "" {
			return unclear("The pod has no node, and no scheduler has said why.")
		}
		return unclear("The scheduler finds no node. Whether the pod asks for too much or the cluster is full was not seen.")
	}
	p := placed[len(placed)-1].Payload
	num := func(k string) int64 { n, _ := analyze.PayloadInt64(p, k); return n }
	if gates := analyze.PayloadStrings(p, "gates"); len(gates) > 0 {
		return unclear("The pod waits for the scheduling gate %s. Who runs the controller for it was not recorded.", strings.Join(gates, ", "))
	}
	if num("matching") == 0 {
		return unclear("No node has the labels that the pod asks for. The selector can be wrong, or the label is missing on the nodes.")
	}
	if claim, where := analyze.VolumeElsewhere(p); claim != "" {
		changes := analyze.PayloadMaps(analyze.NewVersion(v.res.Observations)[v.at.String()].Observation.Payload, "changes")
		if slices.ContainsFunc(changes, func(c map[string]any) bool { return c["field"] == "scheduling rules" }) {
			return workload("The last rollout changed on which nodes the pod may run, and its volume is on %s.", where)
		}
		return unclear("The pod asks for other nodes than the ones that have its volume. The selector, the labels of the nodes or the place of the volume can be wrong.")
	}
	autoscaled := slices.ContainsFunc(v.about("event.recorded"), ofTheAutoscaler)
	for _, r := range analyze.PayloadMaps(p, "resources") {
		name, _ := r["name"].(string)
		offered, _ := analyze.PayloadInt64(r, "offered_by")
		switch {
		case r["too_large"] != true:
		case offered == 0:
			return unclear("No node offers %s. The device can be missing, or its plugin does not run.", name)
		case autoscaled:
			return unclear("The pod asks for %v of %s, and the largest node has %v. An autoscaler looks after the nodes, and it gave the pod none.", r["request"], name, r["largest"])
		default:
			largest, _ := r["largest"].(string)
			if i, ok := analyze.InjectedRequest(v.res.Observations, v.at, name, largest); ok {
				a := fromInjection(i, analyze.Workload(v.res.Observations, v.at))
				a.reason += " The largest node has " + largest + "."
				return a
			}
			return workload("The pod asks for %v of %s, and the largest node has %v.", r["request"], name, r["largest"])
		}
	}
	if num("candidates") == 0 && autoscaled {
		return unclear("No node is large enough for all requests of the pod together. An autoscaler looks after the nodes, and it gave the pod none.")
	}
	if num("candidates") == 0 {
		if i, ok := analyze.Injected(v.res.Observations, v.at, "", "memory request", "cpu request", "ephemeral-storage request"); ok {
			return unclear("No node is large enough for all requests of the pod together, and %s does not set its own %s.", analyze.Workload(v.res.Observations, v.at), i.Field)
		}
		return workload("No node is large enough for all requests of the pod together.")
	}
	if num("open") == 0 {
		taints := analyze.PayloadMaps(p, "untolerated")
		for _, t := range taints {
			if name, _ := t["taint"].(string); !OfTheNode(name) {
				return unclear("Every node that fits has the taint %s. The pod can lack a toleration, or the nodes are not meant for it.", name)
			}
		}
		if num("cordoned") > 0 {
			return platform("Every node that fits is cordoned or has a problem (%s).", strings.Join(analyze.PayloadStrings(p, "cordoned_nodes"), ", "))
		}
		if len(taints) > 0 {
			return platform("Every node that fits has a problem of its own (%v).", taints[0]["taint"])
		}
	}
	switch msg := v.schedulerSays(); {
	case strings.Contains(msg, "Insufficient "):
		return unclear("The nodes that fit have no room. Somebody has to add nodes, or to ask for less.")
	case msg != "":
		return unclear("The scheduler refuses every node. The reason can be a rule of the pod or the state of the nodes.")
	}
	return unclear("The pod has no node, and no scheduler has said why.")
}

func (v *view) schedulerSays() string {
	out := ""
	for _, o := range v.about("event.recorded") {
		if m, _ := o.Payload["message"].(string); o.Payload["reason"] == "FailedScheduling" && m != "" {
			out = m
		}
	}
	return out
}

func nodeDown(v *view) answer {
	if strings.Contains(v.labels["condition"], "Ready=False") {
		return platform("The kubelet itself says that its node is not ready.")
	}
	return platform("")
}

// nodeUnusable gives the node to the platform only for what the owner of a pod
// cannot cause.
func nodeUnusable(v *view) answer {
	kind, _, _ := strings.Cut(v.h.ID, ".")
	switch kind {
	case "nodecordon":
		return platform("Only an account that may change nodes can cordon one. Kubernetes does not record the reason.")
	case "nodetaint":
		return platform("The taint is about the node itself and not about one workload.")
	case "nodedevice":
		if v.has("gone") {
			return platform("The node says which devices it has, and no pod can change that.")
		}
		return platform("The device, its driver and its plugin belong to the node.")
	case "nodeversion":
		return platform("Whoever updates the cluster sets both versions.")
	case "nodefull":
		return unclear("The node has no fault. The cluster can be too small, or its pods can ask for too much.")
	}
	return unclear("Several pods fail only there. What is different on this node was not recorded.")
}

func terminating(v *view) answer {
	if v.has("node") {
		return platform("The node of the pod does not answer, so nobody can confirm that it stopped.")
	}
	return answer{side: model.SideUnclear}
}

var noKindRE = regexp.MustCompile(`the cluster has no kind (\S+) in the API group \S+\.`)

func autoscaling(v *view) answer {
	_, why, _ := strings.Cut(v.h.Claim, ": ")
	if v.has("target") {
		switch g := noKindRE.FindStringSubmatch(why); {
		case strings.Contains(why, "was not checked"):
			return unclear("The autoscaler controller did not find the target, and nobody else looked for it.")
		case g != nil:
			return unclear("The scaleTargetRef names the kind %s. It can be wrong, or the program that brings this kind is not installed.", g[1])
		}
		return workload("The scaleTargetRef of the HorizontalPodAutoscaler leads nowhere, and its owner sets it.")
	}
	switch {
	case v.has("pods"):
		return unclear("The autoscaler gets no metric, and pods of the workload are broken. Look at the pods first.")
	case strings.Contains(why, "the target is a percentage"):
		why, _, _ = strings.Cut(why, ",")
		return workload("%s, and the autoscaler needs it.", sentenceStart(why))
	case strings.HasPrefix(why, "the resource metrics API"):
		return platform("The resource metrics API of the cluster does not answer.")
	}
	return answer{side: model.SideUnclear}
}

func gpu(v *view) answer {
	if strings.Contains(v.h.Claim, "the pod does not ask for one") {
		return workload("The application needs a GPU, and the pod does not ask for one.")
	}
	return answer{side: model.SideUnclear}
}

// notShownRE is the answer of a server for what is not there, and for what it does
// not want to show.
var notShownRE = regexp.MustCompile(`(?i)404 not found|status(?: code)?:? 404`)

// failedUpdate gives an owner only where the message names something that is
// written in the update, or a rule that refused it.
func failedUpdate(v *view) answer {
	_, o, ok := analyze.UpdateFacts(v.res.Observations)
	if !ok {
		return unclear("")
	}
	f := analyze.FailedUpdate(o)
	message, _ := o.Payload["message"].(string)
	switch f.Class {
	case analyze.UpdateValues:
		return workload("The values of the release belong to the application.")
	case analyze.UpdateToolDown:
		if f.Detail != "" {
			return platform("The repo-server of Argo CD does not answer, so no app gets its manifests.")
		}
		return unclear("The part of the tool that builds the manifests did not answer in time. It can be slow or down, or the manifests take too long.")
	case analyze.UpdateToolFull:
		return unclear("The update tool has a problem with its own disk or memory. It can be too small, or the source too large.")
	case analyze.UpdateBuild:
		if !f.Named {
			return unclear("The manifests cannot be built, and the message names no fault in them.")
		}
		return workload("The message names a fault in the manifests, and they come from the source of the update.")
	case analyze.UpdateInvalid, analyze.UpdateImmutable:
		return workload("The API server refuses a field that the update sets.")
	case analyze.UpdateNotFound:
		if notShownRE.MatchString(message) {
			return unclear("The source answers 404. The address can be wrong, or the source hides what the login may not see.")
		}
		return workload("The update names a chart, a version, a branch or a path that the source does not have.")
	case analyze.UpdateForbidden:
		return setup("RBAC or a rule of the update tool does not allow the change.")
	case analyze.UpdateProject:
		return setup("The Argo CD project does not allow it.")
	case analyze.UpdatePolicy:
		return setup("A policy, a webhook or a quota of the cluster refuses the change.")
	case analyze.UpdateWebhookDown:
		return setup("A webhook of the cluster does not answer. Whoever runs it has to repair it.")
	case analyze.UpdateHealth:
		if f.Object.Name != "" {
			return unclear("The update went in. Why %s is not healthy has its own cause.", f.Object)
		}
		return unclear("The update went in. Why something in it is not healthy has its own cause.")
	case analyze.UpdateLogin:
		return unclear("The source refuses the login. The credentials can be old, or the source took the access away.")
	case analyze.UpdateUnreachable:
		return unclear("The source does not answer. The address can be wrong, or the network or the source can be down.")
	case analyze.UpdateNoKind:
		return unclear("The kind is not in the cluster. The update can be wrong, or the CRD can be missing.")
	}
	return unclear("")
}

func updateWaiting(v *view) answer {
	target, _, _ := analyze.UpdateFacts(v.res.Observations)
	if on, _ := target.Payload["waits_for"].(string); on != "" {
		return unclear("It waits for %s. Look at that one first.", on)
	}
	return unclear("")
}

func customRule(v *view) answer {
	if v.h.Side == "" {
		return answer{side: model.SideUnclear}
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(v.h.ID, "rule-"), ".")
	return answer{side: v.h.Side, reason: "Your rule " + id + " says so."}
}

// after returns the text behind a marker, or "".
func after(s, marker string) string {
	_, rest, _ := strings.Cut(s, marker)
	return rest
}

// sentenceStart makes a label start like a sentence. "it" is the resource.
func sentenceStart(s string) string {
	s = strings.TrimRight(strings.TrimSpace(s), ".")
	if s == "" {
		return "Something"
	}
	if rest, ok := strings.CutPrefix(s, "it "); ok {
		return "The route " + rest
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Package together names the one thing behind several verdicts. Two workloads
// have the same cause only when the facts of each of them name the same object.
// That they fail at the same time is no reason.
package together

import (
	"regexp"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/who"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The kinds of a common cause.
const (
	Service   = "service"
	Registry  = "registry"
	Image     = "image"
	Admission = "admission"
	Node      = "node"
	Volume    = "volume"
	// Provisioner is the program that has to make the volumes of claims.
	Provisioner = "provisioner"
	// Scheduler is the one that pods ask for, and that has looked at none of them.
	Scheduler = "scheduler"
	// ConfigMap and Secret are objects that pods need and that are not there, or that
	// lack a key.
	ConfigMap = "configmap"
	Secret    = "secret"
	// LimitRange is the one that gives pods a limit that their workloads do not set.
	LimitRange = "limitrange"
)

// MinScore is how sure a verdict must be before others are compared with it.
const MinScore = 0.75

// Cause is an object that the verdict of an investigation blames.
type Cause struct {
	Kind string `json:"kind"`
	// Name is unique for its kind: a service has its namespace in it.
	Name string `json:"name"`
	// Text completes "Several workloads fail because ...".
	Text string `json:"text"`
	// Next is what to do first.
	Next string `json:"next"`
	// Problem sorts a failed image pull, see analyze.PullProblem.
	Problem string `json:"-"`
	// Pod is the scheduler pod that is not ready, as namespace/name.
	Pod string `json:"-"`
	// Lacks is the key that is missing in a ConfigMap or Secret, or empty when all of it is.
	Lacks string `json:"-"`
}

// Key tells two causes apart.
func (c Cause) Key() string { return c.Kind + "/" + c.Name }

var (
	hookRE   = regexp.MustCompile(`the admission webhook (\S+) (denied|does not answer)`)
	policyRE = regexp.MustCompile(`the admission policy (\S+) denied`)
	quotaRE  = regexp.MustCompile(`the quota (\S+) is used up`)
	nodeRE   = regexp.MustCompile(`^(?:nodenotready|nodepressure)\.(.+)$`)
	// missingRE is the claim of the analyzer missingref. A key without the name of its
	// object says too little.
	missingRE = regexp.MustCompile(`^Missing (?:key "([^"]+)" in )?(ConfigMap|Secret) "([^"]+)"`)
	givenRE   = regexp.MustCompile(`was evicted, set by LimitRange (\S+) and not by the workload`)
	diskRE    = regexp.MustCompile(`^The disk of node (\S+) is full`)
	volumeRE  = regexp.MustCompile(`^(?:The volume of|The storage behind) PersistentVolumeClaim (\S+)`)
)

// Of returns the object behind the verdict, or nil when the verdict is not sure,
// or blames something that belongs to the workload alone.
func Of(res *api.InvestigationResult) *Cause {
	if res == nil || res.Incident == nil {
		return nil
	}
	top := score.Top(res.Hypotheses)
	if top == nil || top.Score == nil || top.Score.Score < MinScore {
		return nil
	}
	switch top.Category {
	case model.CatUpstream:
		ref, ok := who.Upstream(res, top)
		if !ok {
			return nil
		}
		return &Cause{Kind: Service, Name: ref.Namespace + "/" + ref.Name, Text: ref.String() + " is down",
			Next: "look at " + ref.String() + " first: kubetective investigate service/" + ref.Name + " -n " + ref.Namespace}
	case model.CatNodeDown, model.CatNode:
		if g := nodeRE.FindStringSubmatch(top.ID); g != nil {
			return ofNode(g[1], sentence(top.Claim))
		}
	case model.CatStorage:
		if c := givenLimit(top.Claim, who.Subject(res, top).Namespace); c != nil {
			return c
		}
		return fullDisk(top.Claim, res.Incident.Target.Namespace)
	case model.CatScheduling:
		return scheduler(res.Observations)
	case model.CatMissingConfig, model.CatMissingSecret:
		return missing(top.Claim, who.Subject(res, top).Namespace)
	case model.CatPVC:
		return provisioner(res.Observations, top)
	case model.CatCreateBlocked:
		return admission(top.Claim, res.Incident.Target.Namespace)
	case model.CatImage:
		return pull(res, top)
	}
	return nil
}

// Who is the answer that all of them give, or unclear.
func Who(answers []*model.Who) *model.Who {
	var first *model.Who
	for _, w := range answers {
		if w == nil || first != nil && (w.Side != first.Side || w.Resource != first.Resource) {
			return &model.Who{Side: model.SideUnclear, Reason: "The workloads do not have the same answer."}
		}
		if first == nil {
			first = &model.Who{Side: w.Side, Resource: w.Resource, Reason: w.Reason}
		}
	}
	return first
}

// ofNode is a problem of a node, in the words of its own investigation. A node has
// one name for all its problems, so that two of them make one answer.
func ofNode(name, text string) *Cause {
	return &Cause{Kind: Node, Name: name, Text: text, Next: NextForNode(name)}
}

// NextForNode is the command that says what is wrong with a node.
func NextForNode(name string) string {
	return "look at the node: kubetective investigate node/" + name
}

// fullDisk names the disk of a node or a claim. Others can use the same one.
func fullDisk(claim, ns string) *Cause {
	if g := diskRE.FindStringSubmatch(claim); g != nil {
		return ofNode(g[1], sentence(claim))
	}
	// A claim belongs to one namespace, and another one can have the same name.
	if g := volumeRE.FindStringSubmatch(claim); g != nil && ns != "" {
		return &Cause{Kind: Volume, Name: ns + "/" + g[1], Text: sentence(claim),
			Next: "free space in it, or let it grow if its storage class allows that: kubectl describe pvc " + g[1] + " -n " + ns}
	}
	return nil
}

// givenLimit names the LimitRange behind the limit for which the kubelet evicts pods.
func givenLimit(claim, ns string) *Cause {
	g := givenRE.FindStringSubmatch(claim)
	if g == nil || ns == "" {
		return nil
	}
	return &Cause{Kind: LimitRange, Name: ns + "/" + g[1], Text: "their pods use more ephemeral storage than the limit that LimitRange " + g[1] + " of namespace " + ns + " gives them",
		Next: "set own limits in the workloads, or raise the default: kubectl describe limitrange " + g[1] + " -n " + ns}
}

// NeedsObject reports a cause that is an object which pods wait for.
func (c Cause) NeedsObject() bool { return c.Kind == ConfigMap || c.Kind == Secret }

// Object is the name of a cause for people, without its namespace.
func (c Cause) Object() string {
	kind := "ConfigMap"
	if c.Kind == Secret {
		kind = "Secret"
	}
	return kind + " " + c.Name[strings.Index(c.Name, "/")+1:]
}

// missing names the object that the kubelet did not find. Nobody reads a Secret for it.
// Another namespace can have an object with the same name.
func missing(claim, ns string) *Cause {
	g := missingRE.FindStringSubmatch(claim)
	if g == nil || ns == "" {
		return nil
	}
	c := Cause{Kind: strings.ToLower(g[2]), Name: ns + "/" + g[3], Lacks: g[1]}
	return Join([]*Cause{&c})
}

// Join makes one answer of causes with the same key. Workloads can miss different keys of
// one object, and one change to it repairs all of them.
func Join(causes []*Cause) *Cause {
	c := *causes[0]
	if !c.NeedsObject() {
		return &c
	}
	ns, _, _ := strings.Cut(c.Name, "/")
	at, whole := c.Object()+" in namespace "+ns, false
	var keys []string
	for _, x := range causes {
		if x.Lacks == "" {
			whole = true
		} else if !slices.Contains(keys, x.Lacks) {
			keys = append(keys, x.Lacks)
		}
	}
	slices.Sort(keys)
	word := "key "
	if len(keys) > 1 {
		word = "keys "
	}
	lacks := word + strings.Join(keys, ", ")
	switch {
	case len(keys) == 0:
		c.Text = c.Object() + " does not exist in namespace " + ns
		c.Next = "create " + at + ", or correct the name in the workloads"
	case !whole:
		c.Text = at + " does not have the " + lacks
		c.Next = "add the " + lacks + " to " + at + ", or correct the workloads"
	default: // it was made between two tries of the kubelet
		c.Text = at + " was missing for some of them, and does not have the " + lacks
		c.Next = "check that " + at + " exists and has the " + lacks
	}
	return &c
}

// provisioner blames the program that makes the volumes only when it does not run. One
// that runs can refuse one claim for a reason of that claim.
func provisioner(obs []model.Observation, top *model.Hypothesis) *Cause {
	for _, o := range obs {
		p, ok := analyze.ProvisionerOf(o)
		if !ok || p.Problem == "" || "pvc."+o.Resource.Name != top.ID {
			continue
		}
		kind, name, _ := strings.Cut(p.Workload, "/")
		at := model.ResourceRef{Kind: kind, Namespace: p.Namespace, Name: name}
		why := "does not run (" + p.Problem + ")"
		if p.Problem == "scaled to 0" {
			why = "is " + p.Problem
		}
		return &Cause{Kind: Provisioner, Name: at.String(), Text: "the provisioner " + p.Name + " has to make their volumes, and " + at.String() + " " + why,
			Next: "look at " + at.String() + " first: kubetective investigate " + p.Workload + " -n " + p.Namespace}
	}
	return nil
}

// scheduler blames the scheduler only when it has said nothing about the pod. One that
// finds no node has a reason that belongs to the pod or to the nodes.
func scheduler(obs []model.Observation) *Cause {
	for _, o := range obs {
		u, ok := analyze.UnseenPod(obs, o.Resource)
		if o.Kind != "scheduling.none" || !ok {
			continue
		}
		c := &Cause{Kind: Scheduler, Name: u.Scheduler, Text: "no scheduler has looked at their pods. They ask for the scheduler " + u.Scheduler, Next: u.Next("the workloads")}
		if state := u.State(); state != "" {
			c.Text += ". " + state
		}
		if u.Pod != "" {
			c.Pod = "kube-system/" + u.Pod
		}
		return c
	}
	return nil
}

// sentence is the first one of a claim, to go on after "because".
func sentence(claim string) string {
	s, _, _ := strings.Cut(claim, ". ")
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func admission(claim, ns string) *Cause {
	if g := hookRE.FindStringSubmatch(claim); g != nil {
		c := &Cause{Kind: Admission, Name: g[1], Text: "the admission webhook " + g[1] + " refuses their pods", Next: "read which rule refuses them: kubectl get events -A --field-selector reason=FailedCreate"}
		if g[2] != "denied" {
			c.Text = "the admission webhook " + g[1] + " does not answer"
			c.Next = "repair the webhook first. Do not delete it, because then nothing checks what it protects"
		}
		return c
	}
	if g := policyRE.FindStringSubmatch(claim); g != nil {
		return &Cause{Kind: Admission, Name: g[1], Text: "the admission policy " + g[1] + " refuses their pods", Next: "read the policy: kubectl describe validatingadmissionpolicy " + g[1]}
	}
	// A quota counts for one namespace, and another one can have the same name.
	if g := quotaRE.FindStringSubmatch(claim); g != nil && ns != "" {
		return &Cause{Kind: Admission, Name: ns + "/" + g[1], Text: "the quota " + g[1] + " of namespace " + ns + " is used up", Next: "see what uses it: kubectl describe quota " + g[1] + " -n " + ns}
	}
	return nil
}

// pull blames the registry only when it did not answer. An image that is missing
// or refused says nothing about another image of the same registry.
func pull(res *api.InvestigationResult, top *model.Hypothesis) *Cause {
	image := pulledImage(res.Observations)
	if image == "" {
		return nil
	}
	text := top.Claim
	for _, l := range top.Score.Lines {
		text += "\n" + l.Label
	}
	switch p := analyze.PullProblem(text); p {
	case "registry":
		host := RegistryOf(image)
		return &Cause{Kind: Registry, Name: host, Problem: p, Text: "the registry " + host + " does not answer", Next: "check that " + host + " can be reached from the nodes"}
	case "missing":
		return &Cause{Kind: Image, Name: image, Problem: p, Text: "the image " + image + " does not exist", Next: "check the tag of " + image + " in its registry"}
	case "refused":
		return &Cause{Kind: Image, Name: image, Problem: p, Text: "the registry refuses the pull of " + image, Next: "check the pull secret for " + RegistryOf(image)}
	}
	return nil
}

// pulledImage is the image of the container that waits for one. The state of a
// container does not name it, its spec does.
func pulledImage(obs []model.Observation) string {
	i := slices.IndexFunc(obs, func(o model.Observation) bool {
		reason, _ := o.Payload["reason"].(string)
		return o.Kind == "container.waiting" && o.Payload["context"] != true && (strings.Contains(reason, "Image") || reason == "RegistryUnavailable")
	})
	if i < 0 {
		return ""
	}
	for _, o := range obs {
		if o.Kind == "container.spec" && o.Resource == obs[i].Resource && o.Payload["container"] == obs[i].Payload["container"] {
			image, _ := o.Payload["image"].(string)
			return image
		}
	}
	return ""
}

// RegistryOf is the host of an image, by the rules of the container runtimes.
func RegistryOf(image string) string {
	host, _, found := strings.Cut(image, "/")
	if found && (strings.ContainsAny(host, ".:") || host == "localhost") {
		return host
	}
	return "docker.io"
}

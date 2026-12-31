// Package redact removes identifying and secret material from a recorded
// incident so it can be shared — attached to a bug report, contributed as a
// benchmark scenario, or pasted into a postmortem.
//
// The problem this solves: `kubetective record` captures a real cluster.
// Namespaces and workload names identify the organisation; event and log text
// carries hostnames, internal URLs, customer identifiers, and occasionally
// credentials. A recording is safe to keep locally and unsafe to send anywhere,
// and nothing in the tool previously marked that boundary.
//
// Two mechanisms, deliberately different in kind:
//
//	Pseudonymisation — identifiers (namespace, workload, node, container,
//	image) are replaced with sequential aliases assigned in first-appearance
//	order: prod/checkout-7f84c9 → ns-1/pod-1. Deterministic, non-reversible,
//	and correlation-preserving, so the redacted record still replays to the
//	same verdict. Sequential rather than hashed on purpose: a hash of a short
//	name is a dictionary attack away from the original.
//
//	Scrubbing — free text (event messages, log snippets, commit subjects) is
//	pattern-matched for emails, IPs, URLs, tokens, and keys, and the matches
//	are replaced with typed placeholders. Free text cannot be pseudonymised
//	structurally, so this half is best-effort by nature, and the Report says so.
//
// The engine is never told a record was redacted: analyzers read pseudonyms as
// ordinary names, so replay exercises the same code path as the original.
package redact

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// Options controls how aggressively a record is cleaned.
type Options struct {
	// KeepImages leaves container image references intact. Registry hostnames
	// identify the organisation, so this is off by default; benchmark
	// scenarios where the image is the incident (imagepull) may want it on.
	KeepImages bool
	// KeepMessages leaves free text untouched. Off by default. Turning it on
	// keeps event and log text readable at the cost of every guarantee this
	// package makes about secrets.
	KeepMessages bool
}

// Report summarises what a redaction pass changed, so the user can verify
// before sharing rather than trusting the tool.
type Report struct {
	Observations int
	Namespaces   int
	Workloads    int
	Nodes        int
	Containers   int
	Images       int
	// Scrubbed counts pattern hits by kind ("email", "ipv4", …).
	Scrubbed map[string]int
	// TextFields is how many free-text fields were rewritten.
	TextFields int
}

func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d observations processed\n", r.Observations)
	fmt.Fprintf(&b, "  pseudonymised: %d namespace(s), %d workload(s), %d node(s), %d container(s), %d image(s)\n",
		r.Namespaces, r.Workloads, r.Nodes, r.Containers, r.Images)
	fmt.Fprintf(&b, "  free text: %d field(s) rewritten\n", r.TextFields)
	if len(r.Scrubbed) == 0 {
		fmt.Fprintf(&b, "  secrets: no pattern matches\n")
		return b.String()
	}
	keys := make([]string, 0, len(r.Scrubbed))
	for k := range r.Scrubbed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Fprintf(&b, "  secrets scrubbed:\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "    %-14s ×%d\n", k, r.Scrubbed[k])
	}
	return b.String()
}

// scrubbers are ordered: the most specific patterns run first so a private key
// is not partially eaten by the base64 rule.
var scrubbers = []struct {
	name    string
	re      *regexp.Regexp
	replace string
}{
	{"private-key", regexp.MustCompile(`(?s)-----BEGIN[^-]*PRIVATE KEY-----.*?-----END[^-]*PRIVATE KEY-----`), "<private-key>"},
	{"jwt", regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), "<jwt>"},
	{"aws-key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), "<aws-key>"},
	{"bearer", regexp.MustCompile(`(?i)\b(bearer|token|api[-_]?key|password|passwd|secret)\b\s*[:=]\s*\S+`), "$1=<redacted>"},
	{"url", regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"']+`), "<url>"},
	{"email", regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`), "<email>"},
	{"ipv4", regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b`), "<ip>"},
	// Long opaque strings are the residual risk: base64 blobs and hex digests
	// that no named pattern caught.
	{"opaque", regexp.MustCompile(`\b[A-Za-z0-9+/]{40,}={0,2}\b`), "<opaque>"},
}

var quotedImageRE = regexp.MustCompile(`"[^"\s]+[/:][^"\s]+"`)

func builtinGroup(g string) bool {
	return !strings.Contains(g, ".") || strings.HasSuffix(g, ".k8s.io")
}

// WithoutOwners drops the notes about owners, except those that the user asked
// for by name. Use it for facts that leave the machine.
func WithoutOwners(obs []model.Observation) []model.Observation {
	out := make([]model.Observation, 0, len(obs))
	for _, o := range obs {
		if o.Kind != "resource.contact" || o.Payload["chosen"] == true {
			out = append(out, o)
		}
	}
	return out
}

// Scrub removes anything that looks like a secret, an address or an email from
// free text. It keeps names. Use it for text that leaves the terminal.
func Scrub(s string) string {
	for _, sc := range scrubbers {
		s = scrubWith(sc.name, sc.re, sc.replace, s)
	}
	return s
}

// A URL of the machine itself identifies nobody, and it tells a probe of the
// own process from a probe of another service. Only the host is kept.
var loopbackURL = regexp.MustCompile(`^(https?)://localhost(?:[:/?#]|$)`)

func scrubWith(name string, re *regexp.Regexp, replace, s string) string {
	if name != "url" {
		return re.ReplaceAllString(s, replace)
	}
	return re.ReplaceAllStringFunc(s, func(u string) string {
		if m := loopbackURL.FindStringSubmatch(localIP.ReplaceAllString(u, "${1}localhost")); m != nil {
			return m[1] + "://localhost"
		}
		return replace
	})
}

var localIP = regexp.MustCompile(`^(https?://)(?:127\.0\.0\.1|\[::1\])`)

// Well-known Kubernetes names are not organisational identifiers — every
// cluster has a kube-system namespace and a coredns deployment. Pseudonymising
// them removes no information about who runs the cluster and does remove
// information the engine needs: the DNS analyzer recognises coreDNS by name,
// so aliasing it turns a DNS outage into an ordinary crash loop.
//
// The rule is identity, not convenience: a name shared by every Kubernetes
// installation cannot identify one.
var preservedNamespaces = map[string]bool{
	"kube-system":     true,
	"kube-public":     true,
	"kube-node-lease": true,
	"default":         true,
}

var preservedWorkloads = map[string]bool{
	"coredns":                 true,
	"kube-dns":                true,
	"kube-proxy":              true,
	"etcd":                    true,
	"kube-apiserver":          true,
	"kube-scheduler":          true,
	"kube-controller-manager": true,
	"metrics-server":          true,
}

// preservedWorkload matches the analyzer-side convention that a name
// *containing* coredns counts (coredns-5d78c9, coredns-autoscaler).
func preservedWorkload(name string) bool {
	n := strings.ToLower(name)
	if preservedWorkloads[n] {
		return true
	}
	for known := range preservedWorkloads {
		if strings.HasPrefix(n, known+"-") {
			return true
		}
	}
	return false
}

// aliaser hands out stable sequential pseudonyms per category.
type aliaser struct {
	prefix string
	seen   map[string]string
	n      int
	// preserve marks names that pass through unchanged — see
	// preservedNamespaces / preservedWorkloads.
	preserve func(string) bool
}

func newAliaser(prefix string) *aliaser {
	return &aliaser{prefix: prefix, seen: map[string]string{}}
}

func newPreservingAliaser(prefix string, preserve func(string) bool) *aliaser {
	a := newAliaser(prefix)
	a.preserve = preserve
	return a
}

func (a *aliaser) get(original string) string {
	if original == "" {
		return ""
	}
	if a.preserve != nil && a.preserve(original) {
		return original
	}
	if v, ok := a.seen[original]; ok {
		return v
	}
	a.n++
	v := fmt.Sprintf("%s-%d", a.prefix, a.n)
	a.seen[original] = v
	return v
}

// count is the number of distinct originals aliased, including children
// assigned directly by prepareWorkloads rather than through get().
func (a *aliaser) count() int { return len(a.seen) }

// Redactor holds the alias tables for one document, so the same name always
// maps to the same pseudonym across every observation in the record.
type Redactor struct {
	opts       Options
	namespaces *aliaser
	workloads  *aliaser
	nodes      *aliaser
	containers *aliaser
	images     *aliaser
	revisions  map[string]int
	report     Report
}

func New(opts Options) *Redactor {
	return &Redactor{
		opts:       opts,
		namespaces: newPreservingAliaser("ns", func(n string) bool { return preservedNamespaces[n] }),
		workloads:  newPreservingAliaser("workload", preservedWorkload),
		nodes:      newAliaser("node"),
		containers: newAliaser("container"),
		images:     newAliaser("image"),
		revisions:  map[string]int{},
		report:     Report{Scrubbed: map[string]int{}},
	}
}

// prepareWorkloads pre-assigns workload aliases so that naming *relationships*
// survive redaction, not just naming consistency.
//
// Kubernetes encodes ownership in names: deployment "checkout" owns pod
// "checkout-7f84c9". The config-regression analyzer reads that overlap to
// decide a commit touching the deployment is relevant to the pod. Aliasing the
// two independently — workload-1 and workload-2 — destroys the relationship and
// quietly costs the redacted record a point of confidence.
//
// Assigning shortest-first and deriving children from their parent's alias
// keeps the shape: checkout → workload-1, checkout-7f84c9 → workload-1-a.
func (r *Redactor) prepareWorkloads(inc *model.Incident) {
	seen := map[string]bool{}
	var names []string
	add := func(n string) {
		if n == "" || seen[n] {
			return
		}
		seen[n] = true
		names = append(names, n)
	}
	for _, o := range inc.Observations {
		if !strings.EqualFold(o.Resource.Kind, "node") {
			add(o.Resource.Name)
		}
		namespaces, named := updateNames(o)
		for _, ns := range namespaces {
			r.namespaces.get(ns)
		}
		for _, n := range named {
			add(n)
		}
		for key, alias := range identityKeys {
			if alias != "workload" {
				continue
			}
			if v, ok := o.Payload[key].(string); ok {
				add(v)
			}
		}
	}
	// Shortest first so a parent is always aliased before its children; ties
	// broken lexically to stay deterministic.
	sort.Slice(names, func(i, j int) bool {
		if len(names[i]) != len(names[j]) {
			return len(names[i]) < len(names[j])
		}
		return names[i] < names[j]
	})

	childSuffix := map[string]int{}
	for _, n := range names {
		if preservedWorkload(n) {
			continue // passes through unchanged; never a parent or a child
		}
		parent := r.longestAliasedPrefix(n)
		if parent == "" {
			r.workloads.get(n) // fresh top-level alias
			continue
		}
		base := r.workloads.seen[parent]
		childSuffix[base]++
		r.workloads.seen[n] = fmt.Sprintf("%s-%c", base, 'a'+childSuffix[base]-1)
	}
}

// longestAliasedPrefix returns the longest already-aliased name that is a
// prefix of n at a name boundary ("checkout" of "checkout-7f84c9", but not
// "check" of "checkout").
func (r *Redactor) longestAliasedPrefix(n string) string {
	best := ""
	for candidate := range r.workloads.seen {
		if len(candidate) >= len(n) || !strings.HasPrefix(n, candidate) {
			continue
		}
		if next := n[len(candidate)]; next != '-' && next != '.' {
			continue
		}
		if len(candidate) > len(best) || (len(candidate) == len(best) && candidate < best) {
			best = candidate
		}
	}
	return best
}

// Incident returns a redacted copy of the incident. The original is untouched.
func (r *Redactor) Incident(inc *model.Incident) (*model.Incident, Report) {
	if inc == nil {
		return nil, r.report
	}
	r.prepareWorkloads(inc)
	out := &model.Incident{
		ID:   inc.ID,
		Meta: inc.Meta,
	}
	// The target string names the workload under investigation.
	out.Meta.Target = r.resourceString(inc.Meta.Target)
	// A cluster ID is an organisational identifier in its own right.
	if out.Meta.ClusterID != "" {
		out.Meta.ClusterID = "cluster-1"
	}
	if out.Meta.ClusterUID != "" {
		out.Meta.ClusterUID = "cluster-uid-1"
	}

	out.Observations = make([]model.Observation, 0, len(inc.Observations))
	for _, o := range inc.Observations {
		// It names people or teams, and no verdict needs it.
		if o.Kind == "resource.contact" {
			continue
		}
		out.Observations = append(out.Observations, r.observation(o))
	}
	r.report.Observations = len(out.Observations)
	r.report.Namespaces = r.namespaces.count()
	r.report.Workloads = r.workloads.count()
	r.report.Nodes = r.nodes.count()
	r.report.Containers = r.containers.count()
	r.report.Images = r.images.count()

	// The recorded result is a derived view of observations that were just
	// rewritten; carrying it forward would leak the originals through claim
	// strings and evidence labels. Replay regenerates it.
	out.Result = nil
	return out, r.report
}

func (r *Redactor) observation(o model.Observation) model.Observation {
	out := o
	out.Resource = r.resource(o.Resource)
	out.Source = model.SourceRef{System: o.Source.System, Query: r.text(o.Source.Query)}
	out.Payload = r.payload(o.Payload)
	return out
}

func (r *Redactor) resource(ref model.ResourceRef) model.ResourceRef {
	out := ref
	out.Namespace = r.namespaces.get(ref.Namespace)
	if strings.EqualFold(ref.Kind, "node") {
		out.Name = r.nodes.get(ref.Name)
		return out
	}
	out.Name = r.workloads.get(ref.Name)
	return out
}

// resourceString rewrites a "kind/namespace/name" target string.
func (r *Redactor) resourceString(s string) string {
	parts := strings.Split(s, "/")
	switch len(parts) {
	case 3:
		return strings.Join([]string{parts[0], r.namespaces.get(parts[1]), r.workloads.get(parts[2])}, "/")
	case 2:
		return strings.Join([]string{parts[0], r.workloads.get(parts[1])}, "/")
	}
	return s
}

// identityKeys are payload fields that name a thing rather than describe one.
// They are pseudonymised, never scrubbed, so correlation survives.
var identityKeys = map[string]string{
	"container":                 "container",
	"node":                      "node",
	"owner_name":                "workload",
	"workload":                  "workload",
	"scaled_by":                 "workload",
	"pod":                       "workload",
	"volume_name":               "workload",
	"service":                   "workload",
	"root_service":              "workload",
	"failing_pod":               "workload",
	"root_failing_pod":          "workload",
	"dependent":                 "workload",
	"blocked_by":                "workload",
	"webhook":                   "workload",
	"certificate":               "workload",
	"configmap":                 "workload",
	"missing_gateways":          "workload",
	"cordoned_nodes":            "node",
	"down_nodes":                "node",
	"volume_nodes":              "node",
	"active_job":                "workload",
	"holders":                   "workload",
	"refused_callers":           "workload",
	"similar_services":          "workload",
	"backend":                   "workload",
	"port_holders":              "workload",
	"queue":                     "workload",
	"managed_by":                "workload",
	"held_by":                   "workload",
	"operator":                  "workload",
	"link":                      "workload",
	"cr_name":                   "workload",
	"claim":                     "workload",
	"volume":                    "workload",
	"by_name":                   "workload",
	"object_name":               "workload",
	"workloads":                 "workload",
	"budgets":                   "workload",
	"pull_secrets":              "workload",
	"failing_pull_secrets":      "workload",
	"root_failing_pull_secrets": "workload",
}

// structuralKeys carry engine semantics ("OOMKilled", "Running", "MemoryPressure").
// Rewriting them would change the diagnosis, so they pass through untouched.
var structuralKeys = map[string]bool{
	"reason": true, "phase": true, "status": true, "type": true,
	"owner_kind": true, "kind": true, "metric": true, "unit": true,
	"health": true, "sync": true, "controller": true, "workload_health": true, "workload_sync": true,
	"via_kind": true, "link_kind": true, "strategy": true, "failing_reason": true, "root_failing_reason": true, "field": true, "blocked_direction": true,
	"queue_state": true, "queue_reason": true, "held_by_kind": true, "held_by_group": true, "object_group": true, "by_kind": true, "object_kind": true, "backend_kind": true, "workload_kind": true, "unset_resources": true, "scaled_down_by": true, "scaled_down_until": true,
	"resource": true, "lost": true, "need": true, "state": true, "backing": true, "issuer_state": true,
}

// refInText is how messages of Flux name an object: Deployment/prod/api,
// 'prod/shop', release prod/shop.
var refInText = regexp.MustCompile(`(?:\b[A-Z][A-Za-z]+/|'|release )([a-z0-9][a-z0-9-]*)/([a-z0-9](?:[a-z0-9.-]*[a-z0-9])?)`)

// updateNames are the names in a fact about an update that stand nowhere else.
func updateNames(o model.Observation) (namespaces, names []string) {
	p := o.Payload
	if o.Kind == "gitops.state" {
		p, _ = p["update"].(map[string]any)
	} else if o.Kind != "gitops.update" {
		return nil, nil
	}
	for _, k := range []string{"source_object", "waits_for"} {
		ref, _ := p[k].(string)
		if parts := strings.Split(ref, "/"); len(parts) == 3 {
			namespaces, names = append(namespaces, parts[1]), append(names, parts[2])
		}
	}
	message, _ := p["message"].(string)
	for _, m := range refInText.FindAllStringSubmatch(message, -1) {
		namespaces, names = append(namespaces, m[1]), append(names, m[2])
	}
	return namespaces, names
}

func (r *Redactor) payload(p map[string]any) map[string]any {
	if p == nil {
		return nil
	}
	out := make(map[string]any, len(p))
	// Sorted traversal: aliases are numbered in the order they are first seen,
	// so a randomised map walk would make the output non-reproducible.
	for _, k := range sortedKeys(p) {
		v := p[k]
		switch val := v.(type) {
		case string:
			out[k] = r.payloadString(k, val)
		case map[string]string:
			m := make(map[string]string, len(val))
			for _, mk := range sortedStringKeys(val) {
				m[mk] = r.payloadString(mk, val[mk])
			}
			out[k] = m
		case map[string]any:
			out[k] = r.payload(val)
		case []any:
			// Lists carry nested objects in real payloads - a deployment's
			// conditions[] each hold a free-text message naming the replicaset.
			// Passing non-string items through verbatim leaked those.
			list := make([]any, 0, len(val))
			for _, item := range val {
				switch it := item.(type) {
				case string:
					list = append(list, r.payloadString(k, it))
				case map[string]any:
					list = append(list, r.payload(it))
				case []any:
					list = append(list, r.payloadList(k, it))
				default:
					list = append(list, item)
				}
			}
			out[k] = list
		default:
			out[k] = v
		}
	}
	return out
}

// payloadList rewrites a nested list, mirroring the cases in payload.
func (r *Redactor) payloadList(key string, in []any) []any {
	out := make([]any, 0, len(in))
	for _, item := range in {
		switch it := item.(type) {
		case string:
			out = append(out, r.payloadString(key, it))
		case map[string]any:
			out = append(out, r.payload(it))
		case []any:
			out = append(out, r.payloadList(key, it))
		default:
			out = append(out, item)
		}
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedStringKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var hashRE = regexp.MustCompile(`[0-9a-f]{40,64}`)

func (r *Redactor) revision(val string) string {
	if val == "" {
		return ""
	}
	if h := hashRE.FindString(val); h != "" {
		val = h // main@sha1:<hash> and <hash> are the same commit
	}
	n, ok := r.revisions[val]
	if !ok {
		n = len(r.revisions)
		r.revisions[val] = n
	}
	return fmt.Sprintf("%07d", n)
}

var (
	commonTaintRE = regexp.MustCompile(`^(?:[a-z.-]*\.)?kubernetes\.io/|^karpenter\.sh/|^(?:nvidia|amd)\.com/|^(?:ToBeDeletedBy|DeletionCandidateOf)ClusterAutoscaler\b`)
	agentTaintRE  = regexp.MustCompile(`/agent-not-ready\b`)
)

func (r *Redactor) payloadString(key, val string) string {
	if structuralKeys[key] {
		return val
	}
	switch key {
	case "scheduler":
		if val == "default-scheduler" {
			return val
		}
		return r.workloads.get(val)
	case "in_namespace", "root_namespace", "app_namespace", "service_namespace":
		return r.namespaces.get(val)
	case "matches": // the API group of a custom resource names whose it is
		if g := strings.SplitN(val, ".", 2); len(g) == 2 && g[1] != "*" && !builtinGroup(g[1]) {
			return g[0] + ".<redacted>"
		}
		return val
	case "api_version":
		if g, v, ok := strings.Cut(val, "/"); ok && !builtinGroup(g) {
			return "<redacted>/" + v
		}
		return val
	case "namespace_selector", "object_selector", "match_conditions":
		return "<redacted>"
	case "similar", "used_by", "backed_by", "provisioner_workload", "scaled_down", "source_object", "waits_for", "issuer":
		return r.resourceString(val)
	case "scaled_to_zero": // records of v1.6 and older hold only a name
		if !strings.Contains(val, "/") {
			return r.workloads.get(val)
		}
		return r.resourceString(val)
	case "taint_key", "node_taint": // a taint of your own can name a team
		if commonTaintRE.MatchString(val) {
			return val
		} else if agentTaintRE.MatchString(val) {
			return "<redacted>/agent-not-ready"
		}
		return "<redacted>"
	case "queue_message": // names ClusterQueues, flavors and checks, which nothing else holds
		if val == "" || r.opts.KeepMessages {
			return val
		}
		r.report.TextFields++
		return "<redacted>"
	}
	switch key {
	case "failing_message", "root_failing_message":
		// The image of another service stands nowhere else in the record.
		if !r.opts.KeepImages {
			val = quotedImageRE.ReplaceAllStringFunc(val, func(q string) string { return `"` + r.images.get(strings.Trim(q, `"`)) + `"` })
		}
		return r.text(val)
	case "image", "image_from", "image_to", "backend_image":
		if r.opts.KeepImages {
			return val
		}
		return r.images.get(val)
	case "sha", "revision", "applied_revision", "latest_revision":
		// A commit SHA identifies a repository as surely as its URL.
		// The changes of one record still have to be told apart.
		return r.revision(val)
	case "author", "email":
		return "<redacted>"
	}
	if alias, ok := identityKeys[key]; ok {
		switch alias {
		case "node":
			return r.nodes.get(val)
		case "container":
			return r.containers.get(val)
		default:
			return r.workloads.get(val)
		}
	}
	return r.text(val)
}

// text scrubs free text and rewrites any identifier already aliased elsewhere
// in the document — a namespace named in a log line must match the namespace
// pseudonym in the resource ref, or the two stop correlating.
func (r *Redactor) text(s string) string {
	if s == "" {
		return s
	}
	if r.opts.KeepMessages {
		return s
	}
	before := s
	for _, sc := range scrubbers {
		if !sc.re.MatchString(s) {
			continue
		}
		r.report.Scrubbed[sc.name] += len(sc.re.FindAllString(s, -1))
		s = scrubWith(sc.name, sc.re, sc.replace, s)
	}
	s = r.replaceKnownNames(s)
	if s != before {
		r.report.TextFields++
	}
	return s
}

// replaceKnownNames swaps any already-aliased identifier appearing in free
// text for its pseudonym. Longest-first so "checkout-7f84c9" is replaced
// before "checkout".
func (r *Redactor) replaceKnownNames(s string) string {
	type pair struct{ from, to string }
	var pairs []pair
	for _, a := range []*aliaser{r.workloads, r.nodes, r.namespaces, r.containers, r.images} {
		for from, to := range a.seen {
			if len(from) < 3 {
				continue // too short to match safely
			}
			pairs = append(pairs, pair{from, to})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if len(pairs[i].from) != len(pairs[j].from) {
			return len(pairs[i].from) > len(pairs[j].from)
		}
		return pairs[i].from < pairs[j].from // stable across map walks
	})
	// Many services are called "webhook", and the verdict needs this phrase.
	parts := strings.Split(s, refusedCall)
	for i := range parts {
		for _, p := range pairs {
			parts[i] = strings.ReplaceAll(parts[i], p.from, p.to)
		}
	}
	return strings.Join(parts, refusedCall)
}

const refusedCall = `failed calling webhook "`

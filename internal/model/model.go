// Package model defines the core KubeTective data model: normalized observations,
// evidence, the evidence graph, timeline, hypotheses, and incident records.
//
// Everything downstream of the collector boundary works with these types only —
// raw API payloads, log lines, and annotations never leave the collector layer.
package model

import (
	"slices"
	"strings"
	"time"
)

// ResourceRef identifies any resource (Kubernetes today, infra resources later).
type ResourceRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func (r ResourceRef) String() string {
	if r.Namespace == "" || r.Kind == "namespace" { // a namespace is in no other one
		return r.Kind + "/" + r.Name
	}
	return r.Kind + "/" + r.Namespace + "/" + r.Name
}

// SourceRef points at the raw data behind an observation (auditability).
type SourceRef struct {
	System string `json:"system"` // k8s | prometheus | git | argocd | ...
	Query  string `json:"query"`  // e.g. "GET /api/v1/namespaces/prod/pods/checkout-7f84c9"
	RawRef string `json:"raw_ref,omitempty"`
}

// Observation is the normalized fact emitted by a collector. Raw text never
// flows downstream unredacted; it is parsed into Payload or quoted behind
// the redaction policy.
type Observation struct {
	ID         string         `json:"id"`   // content-hashed, stable for dedup
	Kind       string         `json:"kind"` // e.g. "container.terminated", "config.changed", "metric.breach"
	Source     SourceRef      `json:"source"`
	Timestamp  time.Time      `json:"timestamp"`
	Resource   ResourceRef    `json:"resource"`
	Payload    map[string]any `json:"payload"`
	Confidence float64        `json:"confidence"` // 1.0 for API state, lower for heuristics
	Provenance string         `json:"provenance"` // collector id + version
}

// Evidence ties observations to hypothesis claims with an explicit weight and
// strength so every conclusion is traceable and every score explainable.
type Evidence struct {
	ID          string   `json:"id"`
	Observation string   `json:"observation"`           // the first of Facts
	Facts       []string `json:"facts,omitempty"`       // Observation.IDs this was read from
	Claim       string   `json:"claim"`                 // human-readable claim this evidence supports
	Supports    []string `json:"supports,omitempty"`    // hypothesis IDs
	Contradicts []string `json:"contradicts,omitempty"` // hypothesis IDs
	Weight      float64  `json:"weight"`                // from the scoring table
	Strength    float64  `json:"strength"`              // -1..1, analyzer-assigned
	RawLink     string   `json:"raw_link,omitempty"`
}

// EdgeKind enumerates typed evidence-graph edges. CAUSED_BY is reserved for
// analyzers that pass the causality discipline; the LLM
// can never emit it.
type EdgeKind string

const (
	EdgeOwns                 EdgeKind = "OWNS"
	EdgeRunsOn               EdgeKind = "RUNS_ON"
	EdgeSelects              EdgeKind = "SELECTS"
	EdgeRoutesTo             EdgeKind = "ROUTES_TO"
	EdgeMounts               EdgeKind = "MOUNTS"
	EdgeConfiguredBy         EdgeKind = "CONFIGURED_BY"
	EdgeDependsOn            EdgeKind = "DEPENDS_ON"
	EdgeChangedBefore        EdgeKind = "CHANGED_BEFORE"
	EdgeTemporallyCorrelated EdgeKind = "TEMPORALLY_CORRELATED"
	EdgeSupports             EdgeKind = "SUPPORTS"
	EdgeContradicts          EdgeKind = "CONTRADICTS"
	EdgeCausedBy             EdgeKind = "CAUSED_BY"
)

// Edge is a typed, directed relationship in the evidence graph.
type Edge struct {
	From       ResourceRef `json:"from"`
	To         ResourceRef `json:"to"`
	Kind       EdgeKind    `json:"kind"`
	Evidence   []string    `json:"evidence,omitempty"` // Evidence.IDs backing this edge
	Confidence float64     `json:"confidence"`
}

// Graph is the bounded, in-memory evidence graph for one investigation.
type Graph struct {
	Nodes []ResourceRef `json:"nodes"`
	Edges []Edge        `json:"edges"`
	// Bounds records the expansion budgets that were applied, so truncation is
	// visible rather than silent.
	Bounds GraphBounds `json:"bounds"`
}

type GraphBounds struct {
	NodeBudget    int    `json:"node_budget"`
	EdgeBudget    int    `json:"edge_budget"`
	Truncated     bool   `json:"truncated"`
	TruncatedKind string `json:"truncated_kind,omitempty"`
}

// TimelineEvent is one merged, deduplicated, anchored observation.
type TimelineEvent struct {
	Observation Observation `json:"observation"`
	// Offset is relative to the incident onset (e.g. -14m, +3m) so replays read
	// identically across timezones.
	Offset time.Duration `json:"offset"`
}

// HypothesisCategory groups claims for priors, calibration, and rendering.
type HypothesisCategory string

const (
	CatMemory     HypothesisCategory = "memory"
	CatScheduling HypothesisCategory = "scheduling"
	CatImage      HypothesisCategory = "image"
	CatConfig     HypothesisCategory = "config-regression"
	CatCrashLoop  HypothesisCategory = "crashloop"
	CatNode       HypothesisCategory = "node"
	CatProbe      HypothesisCategory = "probe"
	CatHPA        HypothesisCategory = "hpa"
	CatPVC        HypothesisCategory = "pvc"
	CatService    HypothesisCategory = "service"
	CatNetwork    HypothesisCategory = "network"
	CatDNS        HypothesisCategory = "dns"
	CatUnknown    HypothesisCategory = "unknown"

	CatMissingSecret HypothesisCategory = "missing-secret"
	CatMissingConfig HypothesisCategory = "missing-config"
	CatInit          HypothesisCategory = "init-dependency"
	CatStorage       HypothesisCategory = "storage-exhaustion"
	CatCPU           HypothesisCategory = "cpu-throttling"
	CatUpstream      HypothesisCategory = "upstream-dependency"

	CatNetPolicy      HypothesisCategory = "network-policy"
	CatRouting        HypothesisCategory = "routing"
	CatCertificate    HypothesisCategory = "certificate"
	CatCustom         HypothesisCategory = "custom-rule"
	CatCreateBlocked  HypothesisCategory = "pod-creation-blocked"
	CatNodeDown       HypothesisCategory = "node-not-ready"
	CatLoadBalancer   HypothesisCategory = "load-balancer"
	CatVolumeAttach   HypothesisCategory = "volume-attach"
	CatContainerStart HypothesisCategory = "container-start"
	CatJob            HypothesisCategory = "job-failure"
	CatTerminating    HypothesisCategory = "stuck-terminating"
	CatRollout        HypothesisCategory = "rollout-held"
	CatDrain          HypothesisCategory = "drain-blocked"
	CatAutoscaling    HypothesisCategory = "autoscaling-broken"
	CatScaledDown     HypothesisCategory = "scaled-to-zero"
	CatCustomResource HypothesisCategory = "custom-resource"
	CatPermission     HypothesisCategory = "permission-denied"
	CatGPU            HypothesisCategory = "gpu"
	CatSuspended      HypothesisCategory = "suspended"
	CatReadinessGate  HypothesisCategory = "readiness-gate"
	CatFailedUpdate   HypothesisCategory = "failed-update"
	CatUpdateWaiting  HypothesisCategory = "update-waiting"
	CatNodeUnusable   HypothesisCategory = "node-unusable"
)

type HypothesisStatus string

const (
	StatusCandidate HypothesisStatus = "candidate"
	StatusLikely    HypothesisStatus = "likely"
	StatusRuledOut  HypothesisStatus = "ruled-out"
)

// Hypothesis is a scored candidate explanation. The Score breakdown lists every
// contributing evidence line so the score is fully explainable.
type Hypothesis struct {
	ID             string             `json:"id"`
	Claim          string             `json:"claim"`
	ClaimNoLog     string             `json:"claim_without_log,omitempty"` // the claim without log text, set only when the claim has some
	Category       HypothesisCategory `json:"category"`
	Status         HypothesisStatus   `json:"status"`
	Score          *ScoreBreakdown    `json:"score,omitempty"`
	Evidence       []string           `json:"evidence,omitempty"`       // Evidence.IDs supporting
	Contradictions []string           `json:"contradictions,omitempty"` // Evidence.IDs contradicting
	Missing        []string           `json:"missing,omitempty"`        // Evidence.IDs expected but absent
	Action         string             `json:"action,omitempty"`         // what to do, when the rule that made it says so
	Side           Side               `json:"side,omitempty"`           // who has to act, when the rule that made it says so
	AIGenerated    bool               `json:"ai_generated,omitempty"`   // labeled, never CAUSED_BY-capable
}

// WithoutLog is the claim for a reader who must not get log text.
func (h *Hypothesis) WithoutLog() string {
	if h.ClaimNoLog != "" {
		return h.ClaimNoLog
	}
	return h.Claim
}

// AddToClaim puts a sentence without log text behind the claim.
func (h *Hypothesis) AddToClaim(text string) {
	if h.ClaimNoLog != "" {
		h.ClaimNoLog += ". " + text
	}
	h.Claim += ". " + text
}

// ScoreBreakdown is the explainable scoring output.
type ScoreBreakdown struct {
	Margin      float64     `json:"margin"`
	Temperature float64     `json:"temperature"`
	Score       float64     `json:"score"` // sigmoid(margin / temperature)
	Lines       []ScoreLine `json:"lines"`
	GapPenalty  float64     `json:"gap_penalty"`
	Calibrated  bool        `json:"calibrated"`
}

// ScoreLine is one visible contribution to a score.
type ScoreLine struct {
	Label      string  `json:"label"`
	Delta      float64 `json:"delta"` // signed contribution
	EvidenceID string  `json:"evidence_id,omitempty"`
	Log        bool    `json:"log,omitempty"` // the label has log text in it
}

// Finding is a deterministic analyzer output, always evidence-anchored.
type Finding struct {
	ID          string    `json:"id"`
	Analyzer    string    `json:"analyzer"`
	Severity    Severity  `json:"severity"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Evidence    []string  `json:"evidence,omitempty"` // Evidence.IDs
	Timestamp   time.Time `json:"timestamp"`
}

type Severity string

const (
	SevInfo     Severity = "INFO"
	SevWarning  Severity = "WARNING"
	SevHigh     Severity = "HIGH"
	SevCritical Severity = "CRITICAL"
)

// Change is one entry in the "what changed?" ranking.
type Change struct {
	Resource    ResourceRef        `json:"resource"`
	Description string             `json:"description"`
	Timestamp   time.Time          `json:"timestamp"`
	Relevance   float64            `json:"relevance"` // 0..1
	Factors     map[string]float64 `json:"factors,omitempty"`
}

// EvidenceGap is expected-but-missing evidence: a collector was down, a
// permission was missing, or telemetry is not configured. Gaps cap confidence
// and are surfaced in the CLI — never silent.
type EvidenceGap struct {
	Description string `json:"description"`
	Category    string `json:"category"`           // e.g. "permission", "collector-down", "no-metrics"
	Expected    string `json:"expected,omitempty"` // what we wanted (e.g. metric memory.usage)
}

// FiringAlert is the alert that started an investigation. It fired whatever the
// investigation finds.
type FiringAlert struct {
	Name     string `json:"name,omitempty"` // cleaned for display, empty when the payload has none
	Provider string `json:"provider"`
}

// AlertGroup is one answer for a notification with alerts about several targets.
type AlertGroup struct {
	Alerts  int `json:"alerts"`  // firing alerts in the notification, each name and target once
	Targets int `json:"targets"` // different targets that they name
	// Causes are what the facts of several targets name, the largest first.
	Causes []SharedCause `json:"causes"`
	// NotExplained has every alert that none of the causes explains, with a reason.
	NotExplained []GroupedAlert `json:"not_explained"`
	// AnsweredBefore counts alerts whose target was investigated a moment ago.
	AnsweredBefore int `json:"answered_before,omitempty"`
	// Truncated counts alerts that the sender left out.
	Truncated int `json:"truncated,omitempty"`
	// NotInvestigated counts the alerts that have a target nobody looked at.
	NotInvestigated int `json:"not_investigated,omitempty"`
}

// SharedCause is one object that the verdicts of several targets blame.
type SharedCause struct {
	ID         string  `json:"id"`   // kind/name
	Kind       string  `json:"kind"` // service | registry | image | admission | volume | provisioner | scheduler | configmap | secret | limitrange | node
	Name       string  `json:"name"`
	Text       string  `json:"text"`
	Confidence float64 `json:"confidence"` // the lowest of the verdicts
	Who        *Who    `json:"who"`
	Next       string  `json:"next"`
	// Behind is the alerting workload that serves the service, with its own cause.
	Behind      string `json:"behind,omitempty"`
	BehindCause string `json:"behind_cause,omitempty"`
	// Explains has the alerts that are known to be about this. Possible has the
	// ones whose target has this cause, while the alert can mean something else.
	Explains []GroupedAlert `json:"explains"`
	Possible []GroupedAlert `json:"possible"`
	// Record is the record of one of the investigations.
	Record string `json:"record,omitempty"`
}

// GroupedAlert is one alert of a group.
type GroupedAlert struct {
	Alert  string `json:"alert,omitempty"` // cleaned for display
	About  string `json:"about,omitempty"` // such as the disks of a node, cleaned for display
	Target string `json:"target,omitempty"`
	Reason string `json:"reason,omitempty"`
	Record string `json:"record,omitempty"`
}

// Recommendation is deterministic first (rule table); the LLM can paraphrase
// but never invent actions outside the typed table.
type Recommendation struct {
	ID       string   `json:"id"`
	Action   string   `json:"action"` // e.g. "rollback deployment/checkout"
	Risk     Risk     `json:"risk"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence,omitempty"`
}

// Risk of an action/recommendation (blast-radius informed).
type Risk string

const (
	RiskLow    Risk = "LOW"
	RiskMedium Risk = "MEDIUM"
	RiskHigh   Risk = "HIGH"
)

// Categories of evidence gaps that other packages look for.
const (
	GapPermission = "permission"  // Expected holds what may not be read
	GapNotFound   = "not-found"   // the target does not exist
	GapReadFailed = "read-failed" // Expected holds what could not be read
)

// StatusUnknown is the status of an incident that is real and unexplained.
const StatusUnknown = "UNKNOWN"

// StatusNoData is the status when the cluster could not be read. It says
// nothing about the health of the target.
const StatusNoData = "NODATA"

// IncidentSummary is the header card of an investigation.
type IncidentSummary struct {
	ID         string      `json:"id"`
	Target     ResourceRef `json:"target"`
	Status     string      `json:"status"` // e.g. CRASHLOOPBACKOFF
	Severity   Severity    `json:"severity"`
	Confidence float64     `json:"confidence"`
	Onset      time.Time   `json:"onset,omitempty"`
	// Unexplained lists what is visibly broken when no analyzer can name a
	// cause. Status is StatusUnknown exactly when this is set.
	Unexplained []string `json:"unexplained,omitempty"`
	// Note is something to know that is no fault, such as a target with 0 replicas.
	Note string `json:"note,omitempty"`
}

// ResultMeta records how the investigation ran (auditability + performance).
type ResultMeta struct {
	EngineVersion string        `json:"engine_version"`
	Started       time.Time     `json:"started"`
	Duration      time.Duration `json:"duration"`
	// SourcesConfigured are the collectors that took part, also the ones that
	// failed or found nothing.
	SourcesConfigured []string `json:"sources_configured,omitempty"`
	SourcesHit        []string `json:"sources_hit,omitempty"`
	// Cluster is the cluster id that the user set, or the kubeconfig context.
	Cluster string `json:"cluster,omitempty"`
	// ClusterByContext says that Cluster is a context and no id of the user.
	ClusterByContext bool   `json:"-"`
	RecordID         string `json:"record_id,omitempty"` // incident record for replay
	Truncated        bool   `json:"truncated,omitempty"`
}

// Incident is the recorded investigation — the replay and benchmark substrate.
// Stored as JSONL: one Observation per line, append-only.
type Incident struct {
	ID           string                `json:"id"`
	Meta         IncidentMeta          `json:"meta"`
	Observations []Observation         `json:"observations"`
	Result       *IncidentResultRecord `json:"result,omitempty"`
	Resolution   *Resolution           `json:"resolution,omitempty"`
	// Tried is the last action that `kubetective action --apply` asked for. It says
	// nothing about its effect.
	Tried *Resolution `json:"tried,omitempty"`
}

type IncidentMeta struct {
	ClusterID string `json:"cluster_id"` // anonymized
	// ClusterUID tells clusters behind one address apart. Only the record holds
	// it, not what the REST API and MCP return.
	ClusterUID    string `json:"-"`
	K8sVersion    string `json:"k8s_version,omitempty"`
	EngineVersion string `json:"engine_version"`
	RecordVersion int    `json:"record_version"`
	Target        string `json:"target,omitempty"` // request target (for replay)
	UserNote      string `json:"user_note,omitempty"`
}

// Resolution is what fixed an incident.
type Resolution struct {
	Note string    `json:"note"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at"`
}

// PastIncident is an earlier incident with the same cause.
type PastIncident struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Target string    `json:"target"`
	Cause  string    `json:"cause"`
	// SameWorkload is false when another workload failed for the same reason.
	SameWorkload bool        `json:"same_workload"`
	Resolution   *Resolution `json:"resolution,omitempty"`
	// Tried is an action without a sign that it helped.
	Tried *Resolution `json:"tried,omitempty"`
}

// Dependent is a workload that calls the target.
type Dependent struct {
	Workload string `json:"workload"`
	Service  string `json:"service"` // the service it calls
	Failing  bool   `json:"failing"`
}

// IncidentResultRecord is a re-importable result snapshot.
type IncidentResultRecord struct {
	Hypotheses []Hypothesis  `json:"hypotheses,omitempty"`
	Findings   []Finding     `json:"findings,omitempty"`
	Changes    []Change      `json:"changes,omitempty"`
	Gaps       []EvidenceGap `json:"gaps,omitempty"`
}

// EvidenceRequest describes evidence an analyzer would need to strengthen or
// refute a live hypothesis — this drives the adaptive collection loop
// . Lives in model so the collect boundary can carry it
// without an analyze dependency.
type EvidenceRequest struct {
	HypothesisID string
	Description  string
	Collector    string // e.g. "kubernetes", "prometheus"
	QueryHint    string // e.g. "logs" — collector-specific
	Cost         int    // rough relative cost, used by the engine's budget
}

// kindAliases are the short names kubectl users type.
var kindAliases = map[string]string{
	"po": "pod", "pods": "pod",
	"deploy": "deployment", "deployments": "deployment",
	"sts": "statefulset", "statefulsets": "statefulset",
	"ds": "daemonset", "daemonsets": "daemonset",
	"svc": "service", "services": "service",
	"ns": "namespace", "namespaces": "namespace",
	"no": "node", "nodes": "node",
	"jobs": "job",
	"cj":   "cronjob", "cronjobs": "cronjob",
	"ing": "ingress", "ingresses": "ingress",
	"httproutes": "httproute", "gtw": "gateway", "gateways": "gateway",
	"cert": "certificate", "certs": "certificate", "certificates": "certificate",
	"hpas": "hpa", "horizontalpodautoscaler": "hpa", "horizontalpodautoscalers": "hpa",
	"ks": "kustomization", "kustomizations": "kustomization",
	"hr": "helmrelease", "helmreleases": "helmrelease",
	"app": "application", "applications": "application",
	"gitrepo": "gitrepository", "gitrepositories": "gitrepository",
	"ocirepo": "ocirepository", "ocirepositories": "ocirepository",
	"helmrepo": "helmrepository", "helmrepositories": "helmrepository",
	"hc": "helmchart", "helmcharts": "helmchart",
	"buckets": "bucket",
}

// updateKinds are the objects of Flux and Argo CD that can be investigated.
var updateKinds = []string{"kustomization", "helmrelease", "application", "gitrepository", "ocirepository", "helmrepository", "helmchart", "bucket"}

// IsUpdateKind reports an object of Flux or Argo CD. It has no pods of its own.
func IsUpdateKind(kind string) bool { return slices.Contains(updateKinds, CanonicalKind(kind)) }

// CanonicalKind turns a kind as typed into the form records use, so
// "deploy/web" and "deployment/web" are the same workload everywhere.
func CanonicalKind(kind string) string {
	k := strings.ToLower(kind)
	if full, ok := kindAliases[k]; ok {
		return full
	}
	return k
}

// Side is who has to act on a verdict.
type Side string

const (
	SideWorkload Side = "workload"      // the owner of the application
	SideSetup    Side = "cluster-setup" // whoever set a rule in the cluster
	SidePlatform Side = "platform"      // whoever runs the cluster
	SideUnclear  Side = "unclear"       // the facts do not settle it
)

// Sides are all of them.
var Sides = []Side{SideWorkload, SideSetup, SidePlatform, SideUnclear}

// Who says who has to act. It is nil when nothing is wrong.
type Who struct {
	Side Side `json:"side"`
	// Reason is one short text with the fact behind the side.
	Reason string `json:"reason"`
	// Resource is set when its owner has to act and not the one of the target.
	Resource string `json:"resource,omitempty"`
	// NotVisible lists what nobody could look at.
	NotVisible []string `json:"not_visible,omitempty"`
	// Owner is what labels and annotations say. It is information and did not
	// decide the side.
	Owner []OwnerNote `json:"owner,omitempty"`
}

// OwnerNote is one label or annotation that names an owner. Its text comes from
// the cluster and can name a person.
type OwnerNote struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	From  string `json:"from"` // the object that carries it
	// Chosen says that the user named the keys to look for. Only then the text
	// may leave the machine.
	Chosen bool `json:"-"`
}

// Shared is the answer for a place that others can read: a chat, a pull request
// or a model provider. A label named contact often holds an e-mail address.
func (w *Who) Shared() *Who {
	if w == nil {
		return nil
	}
	out := *w
	out.Owner = nil
	for _, o := range w.Owner {
		if o.Chosen {
			out.Owner = append(out.Owner, o)
		}
	}
	return &out
}

// Label is the side in words, with the upstream when it is about that.
func (w *Who) Label() string {
	switch {
	case w.Side == SideWorkload && w.Resource != "":
		return "owner of " + w.Resource
	case w.Side == SideWorkload:
		return "workload owner"
	case w.Side == SideSetup:
		return "cluster setup"
	}
	return string(w.Side)
}

// OwnerText is the owner information in one line, or "".
func (w *Who) OwnerText() string {
	var parts []string
	for _, o := range w.Owner {
		parts = append(parts, o.Key+" "+o.Value)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ", ") + " (" + w.Owner[0].From + ")"
}

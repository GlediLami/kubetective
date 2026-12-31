package scan

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/GlediLami/kubetective/internal/redact"
)

// Operators report the state of a custom resource in status.conditions. The API
// conventions leave the names open, and a type can be good when it is True or
// when it is False:
//
//	https://github.com/kubernetes/community/blob/master/contributors/devel/sig-architecture/api-conventions.md#typical-status-properties
//
// So only types with one meaning in every project count. Where each comes from:
//
//	Ready             nearly all: cert-manager, Crossplane, CloudNativePG, Strimzi, Knative, External Secrets, Rook, KEDA, etcd-druid
//	Available         Prometheus Operator, Cluster API, Argo Rollouts, OpenShift
//	Healthy, Synced   Crossplane packages and resources
//	Reconciled        Prometheus Operator
//	ResourcesApplied  Gardener ManagedResource
//	ResourcesHealthy  Gardener ManagedResource
//	AllMembersReady   Gardener etcd-druid
//	BackupReady       Gardener etcd-druid
//	Degraded          OpenShift
//	Failed, Stalled   kstatus and Flux
//	Failure           Rook, KubeVirt
//	NotReady          Strimzi
//	Error             Percona, which writes its types in small letters
//	InvalidSpec       Argo Rollouts
//	ReconcileSuccess, ClusterAvailable, AllReplicasReady   RabbitMQ
//
// A type whose last word names a fault counts too, such as ReplicaFailure of Argo
// Rollouts or ReconcileError of the Operator SDK.
//
// Unknown is never a fault: the conventions say that it means no answer yet.
// Everything else is left alone. Progressing, Active, Paused, Upgradeable,
// ResourcesProgressing or Fallback are often False on a good object.

// badStatus says for each condition type which status is a problem.
var badStatus = map[string]string{
	"synced": "False", "reconciled": "False", "resourcesapplied": "False",
	"degraded": "True", "failed": "True", "stalled": "True", "failure": "True", "notready": "True",
	"error": "True", "errored": "True", "invalidspec": "True", "reconcilesuccess": "False",
	"resourceshealthy": "False", "allmembersready": "False", "backupready": "False",
	"allreplicasready": "False", "clusteravailable": "False",
	"ready": "False", "healthy": "False", "available": "False",
}

// conditionOrder puts the types first that say why, and Ready behind them.
var conditionOrder = []string{"error", "errored", "invalidspec", "reconcilesuccess", "synced", "reconciled", "resourcesapplied", "degraded", "failed", "stalled", "failure", "notready",
	"resourceshealthy", "allmembersready", "allreplicasready", "backupready", "ready", "healthy", "available", "clusteravailable"}

// faultWords end the name of a type that says what went wrong.
var faultWords = map[string]bool{"failed": true, "error": true, "errored": true, "failure": true, "degraded": true, "stalled": true}

// namesFault reports a type such as ReconcileError. NoError and TolerateFailure say
// something else.
func namesFault(typ string) bool {
	words := wordsOf(typ)
	return len(words) > 0 && !slices.ContainsFunc(words, func(w string) bool { return passedWords[w] }) && faultWords[words[len(words)-1]]
}

// saysError reports a type with which an operator says that something went wrong.
// Degraded and NotReady are often True for some minutes while an object starts.
func saysError(typ string) bool {
	key := strings.ToLower(typ)
	return key == "invalidspec" || !strings.HasSuffix(key, "degraded") && (badStatus[key] == "True" && key != "notready" || namesFault(typ))
}

// pastState reports a condition that is an entry in a list of earlier states. Percona
// adds one for each state, such as error and then ready, and never sets the old ones
// to False. Only the one that status.state names is about now. An error counts again when
// the object still starts long after it.
func pastState(u *unstructured.Unstructured, list []any, typ string, now time.Time) bool {
	if typ == "" || typ != strings.ToLower(typ) {
		return false
	}
	state, _, _ := unstructured.NestedString(u.Object, "status", "state")
	if state == "" || typ == state {
		return false
	}
	last := map[string]int{}
	var since time.Time // of the state now
	for i, x := range list {
		m, _ := x.(map[string]any)
		t, _ := m["type"].(string)
		if last[t] = i + 1; t == state {
			s, _ := m["lastTransitionTime"].(string)
			since, _ = time.Parse(time.RFC3339, s)
		}
	}
	stuck := saysStarting(state) && !since.IsZero() && now.Sub(since) > startingGrace && last["ready"] < last[typ]
	return last[state] > 0 && !stuck
}

// pausedWhen are condition types that say that an operator was told to wait.
var pausedWhen = map[string]bool{"paused": true, "suspended": true, "reconciliationpaused": true, "hibernated": true}

// doneWhen are condition types of objects that run once.
var doneWhen = map[string]bool{"complete": true, "completed": true, "succeeded": true, "finished": true}

// pauseMarks are annotations that stop an operator, and the value that does it.
// An empty value stands for any but "false".
var pauseMarks = map[string]string{
	"crossplane.io/paused":            "",
	"cluster.x-k8s.io/paused":         "",
	"strimzi.io/pause-reconciliation": "",
	"autoscaling.keda.sh/paused":      "",
	"resources.gardener.cloud/ignore": "",
	"cnpg.io/hibernation":             "on",
}

var (
	// startingRE are reasons of an operator that is still at work. A cloud
	// database takes most of an hour.
	startingRE = regexp.MustCompile(`(?i)^(creating|provisioning|progressing|pending|in-?progress|installing|initiali[sz]ing|reconciling|scaling|updating|upgrading|deploying|issuing|binding|waiting|starting|deleting)`)
	// Read them with saysStarting, saysPaused and saysDone.
	pausedRE = regexp.MustCompile(`(?i)paused|suspend|hibernat|scaledtozero`)
	doneRE   = regexp.MustCompile(`(?i)^(\w*completed?|\w*succeeded|finished)$`)
	// offRE are the words for something that is switched off, and personRE for
	// something that waits until a person agrees.
	offRE    = regexp.MustCompile(`(?i)^(stopped|stopped-?by-?user|user-?stopped|halted|off|(powered|switched|turned)-?off|shut-?down|disabled|inactive|\w*standby|scaled-?down|zero-?replicas|paused|suspended|hibernat(ed|ing))$`)
	personRE = regexp.MustCompile(`(?i)^(\w*(wait|pend|need|requir|manual)\w*(approv|confirm)\w*|(approval|confirmation)-?(required|pending|needed)|not-?approved|unapproved)$`)
)

// troubleWords end a reason that names a fault, and turnWords turn a good word around
// wherever they are, such as in NotCompleted.
var (
	troubleWords = map[string]bool{"faulted": true, "crashed": true, "timeout": true, "exceeded": true, "denied": true, "forbidden": true, "rejected": true,
		"refused": true, "invalid": true, "aborted": true, "blocked": true, "stuck": true, "exception": true, "impossible": true, "unavailable": true, "unsuccessful": true}
	turnWords = map[string]bool{"not": true, "never": true, "cannot": true, "partially": true, "partial": true, "incomplete": true, "incompleted": true, "uncompleted": true, "unsucceeded": true}
)

// deniesGood reports a reason such as ProvisioningFailed or Incomplete. It begins or ends
// like one that is fine, and says the opposite.
func deniesGood(reason string) bool {
	words := wordsOf(reason)
	if len(words) == 0 {
		return false
	}
	last := words[len(words)-1]
	if strings.HasSuffix(strings.ToLower(reason), "timedout") {
		return true
	}
	return faultWords[last] || troubleWords[last] || slices.ContainsFunc(words, func(w string) bool { return turnWords[w] })
}

func saysStarting(reason string) bool { return startingRE.MatchString(reason) && !deniesGood(reason) }
func saysPaused(reason string) bool   { return pausedRE.MatchString(reason) && !deniesGood(reason) }
func saysDone(reason string) bool     { return doneRE.MatchString(reason) && !deniesGood(reason) }

// upTypes are the conditions that are bad on everything that does not run. The
// others can still say something about an object that is off.
var upTypes = map[string]bool{"ready": true, "notready": true, "healthy": true, "available": true, "degraded": true, "resourceshealthy": true, "allmembersready": true, "allreplicasready": true, "clusteravailable": true}

const (
	// DefaultGrace is how long an object may be not ready.
	DefaultGrace  = 10 * time.Minute
	startingGrace = time.Hour
	// errorGrace is for an operator that says error, and not only not ready. It is
	// long enough for a conflict or a short outage that the next try gets over.
	errorGrace = 3 * time.Minute
)

// Conditions decide which custom resources a scan reports.
type Conditions struct {
	// Bad adds to the default list or changes it: a condition type, or
	// Kind/Type for one kind, and the status that is a problem: "True", "False"
	// or "ignore".
	Bad map[string]string
	// Ignore are kinds that are not read, as plural.group. * stands for any part.
	Ignore []string
	Grace  time.Duration
}

// Check reports settings that do not mean anything.
func (c Conditions) Check() error {
	for k, v := range c.Bad {
		switch strings.ToLower(v) {
		case "true", "false", "ignore":
		default:
			return fmt.Errorf("scan.conditions: %s is %q, and has to be True, False or ignore", k, v)
		}
	}
	for _, p := range c.Ignore {
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("scan.ignore_kinds: %q is no valid pattern", p)
		}
	}
	return nil
}

func (c Conditions) ignores(plural, group string) bool {
	name := strings.ToLower(plural + "." + group)
	for _, p := range c.Ignore {
		if ok, _ := path.Match(strings.ToLower(p), name); ok {
			return true
		}
	}
	return false
}

// bad returns the status of a type that is a problem for a kind, or "".
func (c Conditions) bad(kind, typ string) string {
	out := badStatus[strings.ToLower(typ)]
	if out == "" && namesFault(typ) {
		out = "True"
	}
	for _, key := range []string{typ, kind + "/" + typ} { // the one for the kind wins
		for k, v := range c.Bad {
			if strings.EqualFold(k, key) {
				out = v
			}
		}
	}
	if strings.EqualFold(out, "ignore") {
		return ""
	}
	return out
}

func (c Conditions) grace() time.Duration {
	if c.Grace > 0 {
		return c.Grace
	}
	return DefaultGrace
}

// fault is a condition that says that an object does not work.
type fault struct {
	typ, status, reason, message string
	since                        time.Time // zero when the operator does not say
}

type verdictOf int

const (
	silent verdictOf = iota // its conditions say nothing that counts
	good
	bad
	young // it says so since a moment ago, and it can pass
)

// judge reads the conditions of a custom resource.
func (c Conditions) judge(u *unstructured.Unstructured, now time.Time) (verdictOf, fault) {
	if u.GetDeletionTimestamp() != nil || pausedObject(u) {
		return silent, fault{}
	}
	list, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	found, early := map[string]fault{}, map[string]fault{}
	var custom, faults []string
	verdict, off := silent, switchedOff(u)
	for _, x := range list {
		m, _ := x.(map[string]any)
		str := func(k string) string { s, _ := m[k].(string); return s }
		typ, status := str("type"), str("status")
		key := strings.ToLower(typ)
		if pastState(u, list, typ, now) {
			continue
		}
		if strings.EqualFold(status, "True") && (pausedWhen[key] || doneWhen[key]) {
			return silent, fault{}
		}
		want := c.bad(u.GetKind(), typ)
		// The Prometheus Operator writes Degraded into the status of Available.
		if want == "" || !strings.EqualFold(status, want) && !(key == "available" && status == "Degraded") {
			if want != "" && (strings.EqualFold(status, "True") || strings.EqualFold(status, "False")) && verdict == silent {
				verdict = good
			}
			continue
		}
		// Knative and Cluster API mark what is no error.
		if str("severity") == "Info" {
			continue
		}
		f := fault{typ: typ, status: status, reason: strings.Join(strings.Fields(redact.Credentials(str("reason"))), " "), message: redact.Credentials(str("message"))}
		if saysDone(f.reason) || saysPaused(f.reason) {
			return silent, fault{}
		}
		if upTypes[key] && (off || offRE.MatchString(f.reason)) || personRE.MatchString(f.reason) {
			continue
		}
		f.since, _ = time.Parse(time.RFC3339, str("lastTransitionTime"))
		began := f.since
		if began.IsZero() {
			began = u.GetCreationTimestamp().Time
		}
		grace := c.grace()
		if c.Grace == 0 && strings.EqualFold(status, "True") && saysError(typ) {
			grace = errorGrace
		}
		if saysStarting(f.reason) {
			grace = max(grace, startingGrace)
		}
		if now.Sub(began) < grace {
			early[key] = f
		} else {
			found[key] = f
		}
		switch {
		case badStatus[key] != "":
		case namesFault(typ):
			faults = append(faults, key)
		default:
			custom = append(custom, key)
		}
	}
	order := slices.Concat(faults, conditionOrder, custom)
	for _, key := range order {
		if f, ok := found[key]; ok {
			return bad, f
		}
	}
	for _, key := range order {
		if f, ok := early[key]; ok {
			return young, f
		}
	}
	if verdict == silent && !off {
		return c.judgePhase(u, now)
	}
	return verdict, fault{}
}

// pausedObject reports an object that somebody stopped, or that has finished.
func pausedObject(u *unstructured.Unstructured) bool {
	for _, f := range []string{"paused", "suspend", "suspended"} {
		if on, _, _ := unstructured.NestedBool(u.Object, "spec", f); on {
			return true
		}
	}
	for k, want := range pauseMarks {
		if v, ok := u.GetAnnotations()[k]; ok && (v == want || want == "" && v != "false") {
			return true
		}
	}
	phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
	return saysDone(phase)
}

// switchedOff reports an object that is not meant to run. Only what somebody asked
// for counts, or a state that has no other reading. A virtual machine that should
// run and does not is a problem.
func switchedOff(u *unstructured.Unstructured) bool {
	spec, _, _ := unstructured.NestedMap(u.Object, "spec")
	for _, f := range []string{"stop", "stopped", "halted", "disabled", "shutdown", "hibernate", "hibernated", "standby", "pause"} {
		if spec[f] == true {
			return true
		}
	}
	if spec["enabled"] == false || spec["running"] == false {
		return true
	}
	if h, _ := spec["hibernation"].(map[string]any); h["enabled"] == true {
		return true
	}
	for _, f := range []string{"replicas", "instances", "numberOfInstances", "size"} {
		if n := spec[f]; n == int64(0) || n == float64(0) {
			return true
		}
	}
	for _, f := range []string{"runStrategy", "state", "desiredState", "powerState"} {
		if s, _ := spec[f].(string); offRE.MatchString(s) {
			return true
		}
	}
	if spec["running"] == true || spec["runStrategy"] == "Always" {
		return false
	}
	for _, f := range []string{"phase", "state", "printableStatus"} {
		if s, _, _ := unstructured.NestedString(u.Object, "status", f); offRE.MatchString(s) {
			return true
		}
	}
	return false
}

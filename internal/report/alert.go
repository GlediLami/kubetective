package report

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/who"
	"github.com/GlediLami/kubetective/pkg/api"
)

// What an alert can be about, by the category of the cause. Every one of these
// can make a container exit again and again.
var crashCauses = []model.HypothesisCategory{
	model.CatCrashLoop, model.CatMemory, model.CatConfig, model.CatProbe, model.CatInit,
	model.CatMissingSecret, model.CatMissingConfig, model.CatContainerStart, model.CatPermission,
	model.CatUpstream, model.CatDNS, model.CatNetwork, model.CatNetPolicy, model.CatStorage,
	model.CatCPU, model.CatGPU, model.CatNode,
}

// These keep a pod from getting that far.
var startCauses = []model.HypothesisCategory{
	model.CatScheduling, model.CatImage, model.CatPVC, model.CatVolumeAttach,
	model.CatCreateBlocked, model.CatNodeDown,
}

var (
	notReadyCauses = slices.Concat(crashCauses, startCauses, []model.HypothesisCategory{
		model.CatReadinessGate, model.CatRollout, model.CatTerminating})
	jobCauses       = slices.Concat(crashCauses, startCauses, []model.HypothesisCategory{model.CatJob, model.CatSuspended})
	placementCauses = []model.HypothesisCategory{
		model.CatScheduling, model.CatCreateBlocked, model.CatNode, model.CatNodeDown}
)

// alertCauses holds the workload alerts of kube-prometheus (kubernetes-mixin,
// alerts/apps_alerts.libsonnet and resource_alerts.libsonnet) whose meaning is
// fixed. A name that is not here can mean anything, so nothing is said about it.
var alertCauses = map[string][]model.HypothesisCategory{
	"KubePodCrashLooping":               crashCauses,
	"KubePodNotReady":                   notReadyCauses,
	"KubeContainerWaiting":              notReadyCauses,
	"KubeDeploymentReplicasMismatch":    notReadyCauses,
	"KubeDeploymentRolloutStuck":        notReadyCauses,
	"KubeStatefulSetReplicasMismatch":   notReadyCauses,
	"KubeStatefulSetUpdateNotRolledOut": notReadyCauses,
	"KubeDaemonSetRolloutStuck":         notReadyCauses,
	"KubeDaemonSetNotScheduled":         placementCauses,
	"KubeDaemonSetMisScheduled":         placementCauses,
	"KubeJobFailed":                     jobCauses,
	"KubeJobNotCompleted":               jobCauses,
	"KubeHpaMaxedOut":                   {model.CatHPA, model.CatAutoscaling},
	"KubeNodeNotReady":                  {model.CatNodeDown},
	"KubeNodeUnreachable":               {model.CatNodeDown},
	"KubeNodeReadinessFlapping":         {model.CatNodeDown},
	"KubeNodePressure":                  {model.CatNode},
	"CPUThrottlingHigh":                 {model.CatCPU},
}

type relation int

const (
	undecided relation = iota // nothing is known about the alert or the cause
	fits
	doesNotFit
)

// relate compares the alert name with the category of a cause.
func relate(name string, cat model.HypothesisCategory) relation {
	switch cat {
	case model.CatUnknown, model.CatCustom, model.CatCustomResource:
		return undecided
	}
	// A PagerDuty title holds the name among other words.
	for _, word := range strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if cats, known := alertCauses[word]; known {
			if slices.Contains(cats, cat) {
				return fits
			}
			return doesNotFit
		}
	}
	return undecided
}

// foundWhere says how the top cause relates to the alert. It is empty when no
// alert fired, or when the cause fits the alert. Only then it is called the
// cause.
func foundWhere(res *api.InvestigationResult, top *model.Hypothesis) string {
	if res.Alert == nil {
		return ""
	}
	where := place(res.Incident.Target)
	if where == "namespace" { // the problem can be in any workload there
		return "found in the same namespace"
	}
	switch relate(res.Alert.Name, top.Category) {
	case fits:
		return ""
	case doesNotFit:
		return "found on the same " + where + " and may not be why the alert fires"
	}
	return "found on the same " + where
}

// OtherMatter is the reason when an alert is known to be about something else.
const OtherMatter = "the alert is about something else"

// Explains reports whether the top cause explains an alert. If not, reason says
// why that stays open.
func Explains(name string, res *api.InvestigationResult) (ok bool, reason string) {
	top := score.Top(res.Hypotheses)
	if top == nil {
		return false, "no cause was found"
	}
	if place(res.Incident.Target) == "namespace" {
		return false, "the alert names only the namespace"
	}
	switch relate(name, top.Category) {
	case fits:
		return true, ""
	case doesNotFit:
		return false, OtherMatter
	}
	return false, "the meaning of this alert is not known"
}

func place(ref model.ResourceRef) string {
	switch ref.Kind {
	case "pod", "deployment", "statefulset", "daemonset", "job", "cronjob":
		return "workload"
	}
	return ref.Kind
}

// Firing says that the alert fires. The name was made safe by the alert
// package, and the scrubber would take a long one for a key.
func Firing(a *model.FiringAlert) string {
	switch {
	case a.Name == "":
		return "The alert is firing."
	case strings.Contains(a.Name, " "):
		return `"` + a.Name + `" is firing.`
	}
	return a.Name + " is firing."
}

// Failed answers an alert or a command whose investigation failed.
func Failed(a *model.FiringAlert, target model.ResourceRef) string {
	text := clean("could not investigate " + target.String() + ", see the server log")
	if a != nil {
		return Firing(a) + "\n" + text
	}
	return text
}

// Unplaced says that alerts about a node were not investigated, and why. It is empty
// for none.
func Unplaced(alerts []alert.Single) string {
	var lines []string
	for _, a := range alerts {
		lines = append(lines, clean(a.Display()+" is firing. It was not investigated: "+a.Why+"."))
	}
	return strings.Join(lines, "\n")
}

// AlertLines says what the investigation means for the alert, or returns nil
// without one. The full report prints them above the cause.
func AlertLines(res *api.InvestigationResult) []string {
	if res.Alert == nil || res.Incident == nil {
		return nil
	}
	first := Firing(res.Alert)
	if quiet(res) {
		first += " " + clean("No Kubernetes fault found on "+res.Incident.Target.String()+".")
	}
	lines := []string{first}
	if top := score.Top(res.Hypotheses); top != nil {
		if found := foundWhere(res, top); found != "" {
			lines = append(lines, "The cause below was "+found+".")
		}
	}
	if n := NotChecked(res); n != "" {
		lines = append(lines, "Not checked: "+n)
	}
	return lines
}

// quiet reports that the target was read and nothing is broken.
func quiet(res *api.InvestigationResult) bool {
	return score.Top(res.Hypotheses) == nil && len(res.Incident.Unexplained) == 0 && res.Incident.Status != model.StatusNoData
}

// maxNotChecked keeps the list to about two lines of a chat.
const maxNotChecked = 3

// NotChecked lists in short form what was not read and could change the
// answer. The report has the full evidence gaps. When an alert fires and
// nothing was found, it also names what was never going to be read.
func NotChecked(res *api.InvestigationResult) string {
	return notChecked(res, res.Alert != nil && quiet(res))
}

// Gaps is NotChecked without the sources that nobody set up.
func Gaps(res *api.InvestigationResult) string { return notChecked(res, false) }

func notChecked(res *api.InvestigationResult, open bool) string {
	var items []string
	add := func(s string) {
		if s != "" && !slices.Contains(items, s) {
			items = append(items, s)
		}
	}
	for _, g := range res.EvidenceGaps { // adaptive rounds repeat a gap
		add(shortGap(g, open))
	}
	for _, s := range silentGaps(res, open) {
		add(s)
	}
	more := len(items) - maxNotChecked
	if more > 0 {
		items = items[:maxNotChecked]
	}
	if open {
		// No collector reads latency, error rates or traces.
		items = append(items, "application metrics")
	}
	if more > 0 {
		items = append(items, fmt.Sprintf("%d more", more))
	}
	return strings.Join(items, ", ")
}

// NotVisible lists what the answer to who acts could not see, as far as it says
// something to the reader. The JSON has the whole list. Nobody reads a line that
// stands on every report, so the parts that no account can read are left out
// when they could not change the answer.
func NotVisible(res *api.InvestigationResult) []string {
	if res.Who == nil {
		return nil
	}
	open := res.Who.Side == model.SideUnclear || res.Who.Side == model.SidePlatform
	refused := slices.ContainsFunc(res.EvidenceGaps, func(g model.EvidenceGap) bool { return g.Expected == "nodes" })
	var out []string
	for _, s := range res.Who.NotVisible {
		if s == who.ControlPlane && !who.ControlPlaneMatters(res) || s == "nodes" && !open && !refused {
			continue
		}
		out = append(out, clean(kindName(s)))
	}
	return out
}

// NotSeen is NotChecked plus what no read was refused for and who acts did not
// see. A hint has its own line.
func NotSeen(res *api.InvestigationResult) string {
	rest := *res
	rest.EvidenceGaps = slices.DeleteFunc(slices.Clone(res.EvidenceGaps), isHint)
	out := NotChecked(&rest)
	for _, s := range NotVisible(res) {
		if (s == "nodes" || s == who.ControlPlane) && !strings.Contains(out, s) {
			if out != "" {
				out += ", "
			}
			out += s
		}
	}
	return out
}

func isHint(g model.EvidenceGap) bool {
	return g.Category == analyze.GapHint || g.Category == analyze.GapNotApplied || g.Category == analyze.GapPort
}

// Hints names changes that may be the cause and have no proof, and a change that
// did not arrive.
func Hints(res *api.InvestigationResult) []string {
	var out []string
	for _, g := range res.EvidenceGaps {
		if isHint(g) {
			s := strings.TrimPrefix(g.Description, analyze.HintPrefix)
			if s = clean(strings.TrimSuffix(s, ".")); !strings.HasSuffix(s, "…") {
				s += "."
			}
			out = append(out, s)
		}
	}
	return out
}

// Facts returns the strongest evidence of the top cause, the heaviest first, at
// most n lines. What argues against the cause is never left out.
func Facts(res *api.InvestigationResult, n int) []model.ScoreLine {
	top := score.Top(res.Hypotheses)
	if top == nil {
		return nil
	}
	lines := slices.Clone(top.Score.Lines)
	slices.SortStableFunc(lines, func(a, b model.ScoreLine) int {
		return int(math.Abs(b.Delta) - math.Abs(a.Delta))
	})
	i := slices.IndexFunc(lines, func(l model.ScoreLine) bool { return l.Delta < 0 })
	if i >= n && n > 0 {
		lines[n-1] = lines[i]
	}
	return lines[:min(n, len(lines))]
}

// silentGaps finds the sources that gave nothing without an error.
func silentGaps(res *api.InvestigationResult, open bool) []string {
	configured := func(id string) bool { return slices.Contains(res.Meta.SourcesConfigured, id) }
	if !configured("kubernetes") {
		return nil // a replay does not know what was configured
	}
	pods, series, logs, loki := false, false, false, false
	for _, o := range res.Observations {
		switch o.Kind {
		case "pod.state":
			pods = true
		case "metric.series":
			series = true
		case "log.snippet":
			logs = true
			loki = loki || o.Source.System == "loki"
		}
	}
	failed := slices.ContainsFunc(res.EvidenceGaps, func(g model.EvidenceGap) bool {
		return strings.HasPrefix(g.Description, "collector prometheus ")
	})
	var out []string
	if configured("prometheus") && !failed && pods && !series {
		out = append(out, "Prometheus (no data for these pods)")
	}
	if !open {
		return out
	}
	if !configured("prometheus") {
		out = append(out, "Prometheus (not configured)")
	}
	unread := slices.ContainsFunc(res.EvidenceGaps, func(g model.EvidenceGap) bool { return strings.HasPrefix(g.Expected, "pods/log") })
	if pods && !logs && !unread {
		out = append(out, "container logs (none read)")
	}
	if configured("loki") && !loki {
		if res.Incident.Target.Kind == "pod" {
			out = append(out, "Loki (no lines received)")
		} else {
			out = append(out, "Loki (only asked about single pods)")
		}
	}
	return out
}

var (
	failedRE = regexp.MustCompile(`^(collector|analyzer) (\S+) failed: (?s:(.*))$`)
	quotedRE = regexp.MustCompile(`"[^"]*"`)
)

var sourceNames = map[string]string{
	"kubernetes": "Kubernetes", "prometheus": "Prometheus", "loki": "Loki",
	"git": "git history", "gitops": "GitOps state",
}

// shortGap describes a gap in a few words. Metrics that were not asked for
// because there is no pod only matter when nothing was found.
func shortGap(g model.EvidenceGap, open bool) string {
	if m := failedRE.FindStringSubmatch(g.Description); m != nil {
		name := m[2]
		if m[1] == "analyzer" {
			name = "the " + name + " rule"
		} else if n, ok := sourceNames[name]; ok {
			name = n
		}
		if strings.Contains(m[3], "no pod targets") {
			if !open {
				return ""
			}
			return name + " (no pods to ask about)"
		}
		return clean(name + " (" + failure(m[3]) + ")")
	}
	if g.Category == model.GapPermission && g.Expected != "" {
		return clean(kindName(g.Expected) + " (access denied)")
	}
	if g.Category == model.GapReadFailed && strings.Contains(g.Expected, " in full") {
		return clean(g.Expected) // nothing failed, it is a limit
	}
	if g.Category == model.GapReadFailed && g.Expected != "" {
		return clean(kindName(g.Expected) + " (" + failure(g.Description) + ")")
	}
	s := g.Expected
	if s == "" {
		s = g.Description
	}
	s = clean(s)
	if r := []rune(s); len(r) > 70 {
		s = strings.TrimSpace(string(r[:69])) + "…"
	}
	return s
}

// plainNames are what people call these kinds.
var plainNames = map[string]string{
	"pods/log":                 "container logs",
	"applications.argoproj.io": "Argo CD",
	"kustomizations.kustomize.toolkit.fluxcd.io": "Flux Kustomizations",
	"helmreleases.helm.toolkit.fluxcd.io":        "Flux HelmReleases",
	"workloads.kueue.x-k8s.io":                   "Kueue",
	"scaledobjects.keda.sh":                      "KEDA",
}

// kindName shortens what a gap names, such as "pods in kube-system".
func kindName(what string) string {
	kind, _, _ := strings.Cut(what, " ")
	if name := plainNames[kind]; name != "" {
		return name
	}
	return what
}

// failure sorts an error into a word. Quoted parts are names and URLs, which
// can hold any of these words.
func failure(msg string) string {
	msg = strings.ToLower(quotedRE.ReplaceAllString(msg, ""))
	for _, c := range []struct{ word, says string }{
		{"deadline exceeded", "timeout"}, {"timeout", "timeout"}, {"timed out", "timeout"},
		{"forbidden", "access denied"}, {"(403)", "access denied"},
		{"unauthorized", "login refused"}, {"(401)", "login refused"},
		{"not found", "not found"}, {"(404)", "not found"},
		{"no answer", "no answer"}, {"connection refused", "not reachable"}, {"no such host", "not reachable"}, {"no route to host", "not reachable"},
	} {
		if strings.Contains(msg, c.word) {
			return c.says
		}
	}
	return "failed"
}

// Link is the page of the incident in the web console, or empty without a
// base URL or a record.
func Link(base string, res *api.InvestigationResult) string {
	id := recordName(res.Meta.RecordID)
	if base == "" || id == "" {
		return ""
	}
	return base + "/incidents/" + url.PathEscape(id)
}

// RecordName is the id of the record of a result, or "".
func RecordName(res *api.InvestigationResult) string { return recordName(res.Meta.RecordID) }

// recordName is the ID in the path of a record.
func recordName(path string) string {
	return strings.TrimSuffix(path[strings.LastIndexAny(path, `/\`)+1:], ".jsonl")
}

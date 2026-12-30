package analyze

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/model"
)

// UpdateClass is why an update of Flux or Argo CD did not go through.
type UpdateClass string

const (
	UpdateWaits       UpdateClass = "waits"       // for another object
	UpdateHealth      UpdateClass = "health"      // applied, and something in it does not get healthy
	UpdateLogin       UpdateClass = "login"       // the source refuses the credentials
	UpdateUnreachable UpdateClass = "unreachable" // no connection to the source
	UpdateNotFound    UpdateClass = "not-found"   // chart, version, branch or path
	UpdateNoSource    UpdateClass = "no-source"   // the source object is missing or has nothing yet
	UpdateValues      UpdateClass = "values"
	UpdateDecrypt     UpdateClass = "decrypt"
	UpdateBuild       UpdateClass = "build"
	UpdateToolDown    UpdateClass = "tool-down" // the part that builds the manifests does not answer
	UpdateToolFull    UpdateClass = "tool-full" // it has no disk or memory left
	UpdateInvalid     UpdateClass = "invalid"   // the API server says a field is wrong
	UpdateImmutable   UpdateClass = "immutable"
	UpdateForbidden   UpdateClass = "forbidden" // RBAC, or a rule of Flux
	UpdateProject     UpdateClass = "project"   // the AppProject
	UpdatePolicy      UpdateClass = "policy"    // an admission webhook, a policy or a quota
	UpdateWebhookDown UpdateClass = "webhook-down"
	UpdateNoKind      UpdateClass = "no-kind"
	UpdateTimeout     UpdateClass = "timeout"
	UpdateTest        UpdateClass = "test"
	UpdateLocked      UpdateClass = "locked"
	UpdateNotSeen     UpdateClass = "not-seen"
	UpdateOther       UpdateClass = "other"
)

// UpdateFault is a failed update in terms of a user.
type UpdateFault struct {
	Class UpdateClass
	// Object is what the message names: the workload that is not healthy, or the
	// object that was refused. Its kind is lower case, as in a target.
	Object model.ResourceRef
	// Detail is a name out of the message, such as the webhook.
	Detail string
	// Field and Value are what the API server does not accept, when the message
	// says so. Value is as in the message, with its quotes.
	Field, Value string
	// Named is set when the message of a failed build names a fault in the
	// manifests. The tools put the same words in front of every other failure.
	Named bool
}

var (
	// Flux: "timeout waiting for: [Deployment/prod/api status: 'InProgress']".
	fluxObjectRE = regexp.MustCompile(`\b([A-Z][A-Za-z]+)/([a-z0-9-]+)/([a-z0-9](?:[a-z0-9.-]*[a-z0-9])?)`)
	// Argo CD: "waiting for healthy state of apps/Deployment/api".
	argoObjectRE = regexp.MustCompile(`^waiting for (?:healthy state of|completion of hook|deletion of) ([a-z0-9.-]*)/([A-Z][A-Za-z]+)/([a-z0-9][a-z0-9.-]*)`)

	// Helm: "server-side apply failed for object prod/api apps/v1, Kind=Deployment".
	helmObjectRE = regexp.MustCompile(`\bobject ([a-z0-9-]*)/([a-z0-9](?:[a-z0-9.-]*[a-z0-9])?) [a-z0-9./]*, Kind=([A-Z][A-Za-z]+)`)
	// "spec.type: Unsupported value: "loadbalancer"". A long value is a dump of the
	// object and helps nobody.
	wrongFieldRE   = regexp.MustCompile(`([a-zA-Z][\w./\[\]-]*): (Unsupported|Invalid|Duplicate|Required) value(?:: ("(?:[^"\\]|\\.){0,60}"|-?[0-9.]+|true|false)(?:$|[^\w.]))?`)
	unknownFieldRE = regexp.MustCompile(`unknown field "([^"]+)"`)

	loginRE       = regexp.MustCompile(`(?i)authentication (?:required|failed)|unable to authenticate|permission denied|unauthorized|40[13] forbidden|status(?: code)?:? 40[13]|access denied|invalid (?:username|credentials|password)|could not read username|bad credentials|denied: |repository not found`)
	unreachableRE = regexp.MustCompile(`(?i)no such host|i/o timeout|connection (?:refused|reset|timed out)|deadline exceeded|no route to host|network is unreachable|could ?n.t resolve host|too many requests|rate limit|x509:|tls: |tls handshake|temporary failure in name resolution|server misbehaving|50[0-9] (?:bad gateway|service unavailable|gateway timeout|internal server error)|status(?: code)?:? 50[0-9]`)
	notFoundRE    = regexp.MustCompile(`(?i)couldn't find remote ref|reference not found|no '[^']*' chart with version|no chart (?:version|name) found|chart .{0,80}not found|path not found|app path does not exist|unable to resolve .{0,80} to a commit|manifest unknown|404 not found|status(?: code)?:? 404|no match found for semver|no matching (?:version|tag)|not found: manifest|failed to resolve commit|improper constraint`)
	noSourceRE    = regexp.MustCompile(`(?i)source artifact not found|does not have an artifact|could not get source object|(?:repository|chart|bucket) '[^']*' not found|failed to get source|no artifact`)
	decryptRE     = regexp.MustCompile(`(?i)\bsops\b|decrypt`)
	valuesRE      = regexp.MustCompile(`(?i)values don't meet the specification|chart values|valuesFrom|could not resolve .{0,40} values|failed to (?:compose|merge) values`)
	buildRE       = regexp.MustCompile(`(?i)kustomize build failed|accumulating resources|manifest generation error|failed to generate manifest|error converting yaml|yaml: |parse error at|execution error at|template: |failed to (?:load|parse) |unable to build kubernetes objects|failed exit status`)
	// The faults of the build that are written in the manifests.
	manifestRE = regexp.MustCompile(`(?i)accumulating resources|error converting yaml|yaml: |parse error at|execution error at|template: |failed to parse |failed to load values|error validating|(?:values|kustomization|chart)[^ /]*: no such file`)
	remoteRE   = regexp.MustCompile(`(?i)git (?:fetch|clone)|https?://`)
	// The faults of the tool itself.
	repoServerRE  = regexp.MustCompile(`(?i):8081\b|repo-server`)
	noReplyRE     = regexp.MustCompile(`(?i)code = (?:unavailable|deadlineexceeded|canceled|resourceexhausted)|context canceled`)
	toolFullRE    = regexp.MustCompile(`(?i)no space left|ENOSPC|disk quota exceeded|read-only file system|input/output error|too many open files|cannot allocate memory|signal: killed|/tmp\S*: permission denied`)
	webhookRE     = regexp.MustCompile(`admission webhook "([^"]+)" denied the request`)
	webhookDownRE = regexp.MustCompile(`failed calling webhook "([^"]+)"`)
	vapRE         = regexp.MustCompile(`ValidatingAdmissionPolicy '([^']+)'`)
	policyRE      = regexp.MustCompile(`(?i)violates PodSecurity|exceeded quota`)
	projectRE     = regexp.MustCompile(`(?i)not permitted in project|is not allowed in project|do not match any of the allowed destinations|not found in project|references project`)
	forbiddenRE   = regexp.MustCompile(`(?i)is forbidden|cannot (?:get|list|patch|create|update|delete) resource|cross-namespace references have been blocked`)
	immutableRE   = regexp.MustCompile(`(?i)field is immutable|updates to statefulset spec for fields other than|cannot change roleref`)
	noKindRE      = regexp.MustCompile(`(?i)no matches for kind|could not find the requested resource|ensure CRDs are installed first|CRD is installed on the destination|could not find version`)
	invalidRE     = regexp.MustCompile(`(?i) is invalid|invalid value|required value|unknown field|strict decoding error|\((?:invalid|badrequest)\)|unsupported value|cannot unmarshal`)
	lockedRE      = regexp.MustCompile(`(?i)another operation \(install/upgrade/rollback\) is in progress`)
	timeoutRE     = regexp.MustCompile(`(?i)deadline exceeded|timed out waiting|timeout waiting`)
)

// fetchReasons are those of a release or an app whose source is the problem.
var fetchReasons = []string{"ChartFailed", "ComparisonError", "InvalidSpecError"}

// UpdateState reads the state of a gitops.update fact.
func UpdateState(o model.Observation) string { return str(o.Payload, "state") }

func brokenUpdate(o model.Observation) bool {
	return slices.Contains([]string{"failed", "waiting"}, UpdateState(o))
}

// UpdateFacts finds the update that was investigated, and the object that failed.
// That is the update or its source: Flux keeps the last good version of a source,
// so the update can be ready while nothing new arrives.
func UpdateFacts(obs []model.Observation) (target, failed model.Observation, ok bool) {
	var around []model.Observation
	found := false
	for _, o := range obs {
		if o.Kind != "gitops.update" {
			continue
		}
		if o.Payload["context"] == true {
			around = append(around, o)
		} else if !found {
			target, found = o, true
		}
	}
	if !found {
		return target, failed, false
	}
	reason := str(target.Payload, "reason")
	if UpdateState(target) == "ok" || reason == "ArtifactFailed" || reason == "SourceNotReady" {
		for _, o := range around {
			if o.Resource.String() == str(target.Payload, "source_object") && brokenUpdate(o) {
				return target, o, true
			}
		}
	}
	return target, target, brokenUpdate(target)
}

// UpdateTool is the name of the controller behind an update.
func UpdateTool(o model.Observation) string {
	if o.Resource.Kind == "application" {
		return "Argo CD"
	}
	return "Flux"
}

// FailedUpdate reads why an update failed out of a gitops.update fact.
func FailedUpdate(o model.Observation) UpdateFault {
	reason, message := str(o.Payload, "reason"), str(o.Payload, "message")
	f := UpdateFault{Object: updateObject(o, message)}
	has := func(re *regexp.Regexp) bool { return re.MatchString(message) }
	name := func(re *regexp.Regexp) bool {
		m := re.FindStringSubmatch(message)
		if m != nil {
			f.Detail = m[1]
		}
		return m != nil
	}
	fetched := slices.Contains(fetchReasons, reason) || IsUpdateSource(o.Resource.Kind)
	building := fetched || reason == "BuildFailed" || has(buildRE)
	f.Named = has(manifestRE) && !has(remoteRE)
	switch {
	case str(o.Payload, "state") == "waiting":
		f.Class = UpdateWaits
	case reason == "NotSeen":
		f.Class = UpdateNotSeen
	case reason == "HealthCheckFailed" || reason == "SyncWaiting" || argoObjectRE.MatchString(message):
		f.Class = UpdateHealth
	case reason == "TestFailed":
		f.Class = UpdateTest
	case reason == "AuthenticationFailed":
		f.Class = UpdateLogin
	case has(decryptRE):
		f.Class = UpdateDecrypt
	case has(projectRE):
		f.Class = UpdateProject
	case reason == "AccessDenied":
		f.Class = UpdateForbidden
	case reason == "ArtifactFailed" || reason == "SourceNotReady":
		f.Class = UpdateNoSource
		if has(notFoundRE) && !has(noSourceRE) {
			f.Class = UpdateNotFound
		}
	case has(noSourceRE) && fetched:
		f.Class = UpdateNoSource
	case building && has(toolFullRE):
		f.Class = UpdateToolFull
	case building && has(repoServerRE) && (has(unreachableRE) || has(noReplyRE)):
		f.Class, f.Detail = UpdateToolDown, "repo-server"
	case fetched && has(notFoundRE):
		f.Class = UpdateNotFound
	case fetched && has(loginRE):
		f.Class = UpdateLogin
	case has(noKindRE):
		f.Class = UpdateNoKind
	case building && has(noReplyRE) && !strings.Contains(message, "dial tcp"):
		f.Class = UpdateToolDown
	case building && has(unreachableRE) && !has(webhookDownRE):
		f.Class = UpdateUnreachable
	case has(valuesRE) || reason == "ValuesError":
		f.Class = UpdateValues
	case reason == "BuildFailed" && has(notFoundRE):
		f.Class = UpdateNotFound
	case reason == "BuildFailed" || has(buildRE):
		f.Class = UpdateBuild
	case name(webhookRE) || name(vapRE):
		f.Class = UpdatePolicy
	case name(webhookDownRE):
		f.Class = UpdateWebhookDown
	case has(policyRE):
		f.Class = UpdatePolicy
	case has(immutableRE):
		f.Class = UpdateImmutable
	case has(forbiddenRE):
		f.Class = UpdateForbidden
	case has(invalidRE):
		f.Class = UpdateInvalid
		if m := wrongFieldRE.FindStringSubmatch(message); m != nil {
			f.Field, f.Value = m[1], m[3]
			if m[2] == "Required" {
				f.Detail, f.Value = "required", ""
			}
		} else if m := unknownFieldRE.FindStringSubmatch(message); m != nil {
			f.Field, f.Detail = m[1], "unknown"
		}
	case has(lockedRE):
		f.Class = UpdateLocked
	case has(timeoutRE):
		f.Class = UpdateTimeout
	default:
		f.Class = UpdateOther
	}
	return f
}

// IsUpdateSource reports a kind that Flux fetches manifests or charts with.
func IsUpdateSource(kind string) bool {
	return slices.Contains([]string{"gitrepository", "ocirepository", "helmrepository", "helmchart", "bucket"}, kind)
}

// updateObject finds the object that a message names first.
func updateObject(o model.Observation, message string) model.ResourceRef {
	if m := argoObjectRE.FindStringSubmatch(message); m != nil {
		return model.ResourceRef{Kind: strings.ToLower(m[2]), Namespace: str(o.Payload, "app_namespace"), Name: strings.Trim(m[3], ".-")}
	}
	if m := fluxObjectRE.FindStringSubmatch(message); m != nil {
		return model.ResourceRef{Kind: strings.ToLower(m[1]), Namespace: m[2], Name: m[3]}
	}
	if m := helmObjectRE.FindStringSubmatch(message); m != nil {
		return model.ResourceRef{Kind: strings.ToLower(m[3]), Namespace: m[1], Name: m[2]}
	}
	return model.ResourceRef{}
}

// UpdateObjects lists every object that a message names, for a check that waits
// for several.
func UpdateObjects(o model.Observation) []model.ResourceRef {
	message := str(o.Payload, "message")
	var out []model.ResourceRef
	for _, m := range fluxObjectRE.FindAllStringSubmatch(message, -1) {
		out = append(out, model.ResourceRef{Kind: strings.ToLower(m[1]), Namespace: m[2], Name: m[3]})
	}
	if first := updateObject(o, message); first.Name != "" && !slices.Contains(out, first) {
		out = append(out, first)
	}
	return out
}

// Age is a duration as people say it.
func Age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < 2*time.Minute:
		return "1 minute"
	case d < 2*time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

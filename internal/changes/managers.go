package changes

import (
	"encoding/json"
	"regexp"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// hasField reports whether a manager owns a field below the path. Without proof it
// does not.
func hasField(f metav1.ManagedFieldsEntry, path ...string) bool {
	tree := fields(f)
	for _, p := range path {
		var next map[string]json.RawMessage
		raw, ok := tree[p]
		if !ok || json.Unmarshal(raw, &next) != nil {
			return false
		}
		tree = next
	}
	return true
}

func fields(f metav1.ManagedFieldsEntry) map[string]json.RawMessage {
	var tree map[string]json.RawMessage
	if f.FieldsV1 == nil || json.Unmarshal(f.FieldsV1.GetRawBytes(), &tree) != nil {
		return nil
	}
	return tree
}

// ownsContent reports whether a manager owns more than metadata and status.
func ownsContent(f metav1.ManagedFieldsEntry) bool {
	for k := range fields(f) {
		if k != "f:metadata" && k != "f:status" {
			return true
		}
	}
	return false
}

// editor is the manager that changed the fields below the path at a time. A manager
// that did more later has only that time, so it can have been this one too. Then the
// answer is empty, because a wrong name blames somebody.
func editor(o metav1.Object, at time.Time, path ...string) string {
	return only(o.GetManagedFields(), at, rolloutSlack, func(f metav1.ManagedFieldsEntry) bool { return hasField(f, path...) })
}

// creator is the manager that made the object, if that is certain.
func creator(o metav1.Object) string {
	return only(o.GetManagedFields(), o.GetCreationTimestamp().Time, 2*time.Second, ownsContent)
}

// only is the one manager that can have made a change at a time.
func only(list []metav1.ManagedFieldsEntry, at time.Time, slack time.Duration, can func(metav1.ManagedFieldsEntry) bool) string {
	name, near := "", false
	for _, f := range list {
		if f.Subresource == "status" || slices.Contains(noise, f.Manager) || !can(f) {
			continue
		}
		if f.Time == nil {
			return "" // it can have been this one. Kubernetes 1.36 keeps no time for kubectl scale
		}
		if at.Sub(f.Time.Time) >= slack {
			continue
		}
		if name != "" && name != f.Manager {
			return ""
		}
		name, near = f.Manager, near || f.Time.Sub(at) < slack
	}
	if !near {
		return ""
	}
	return name
}

// tools are the names that programs give themselves. Everything else can have been
// chosen by a person, with --field-manager or in a script.
var tools = regexp.MustCompile(`^(?:kubectl(?:-(?:client-side-apply|last-applied|create|edit|patch|set|rollout|scale|label|annotate|run|expose|autoscale|replace|taint|cordon|drain))?` +
	`|helm|Helm|HashiCorp|Terraform|terraform|pulumi-kubernetes|keda|keda-operator|cainjector|karpenter|kyverno|rancher|k9s|Lens|werf|skaffold|kapp|before-first-apply` +
	`|argocd|argocd-(?:controller|application-controller|server)|argo-rollouts|rollouts-controller|flagger` +
	`|(?:kustomize|helm|source|notification|image-automation|image-reflector)-controller|flux|flux-client-side-apply` +
	`|cert-manager(?:-[a-z]+){0,3}|external-dns|external-secrets|kube-downscaler|prometheus-operator|PrometheusOperator|istiod|pilot-discovery|gatekeeper|reloader|Reloader)$`)

// unnamed stands for a manager that is not known as a tool.
const unnamed = "a manager that is not named here"

// Shared is the list for others: Slack, Markdown, REST and MCP. A field manager can
// have the name of a person, so only known tools are named there.
func (r *Result) Shared() *Result {
	out := *r
	out.Changes = slices.Clone(r.Changes)
	for i := range out.Changes {
		if c := &out.Changes[i]; c.By != "" && !tools.MatchString(c.By) {
			c.By = unnamed
		}
	}
	return &out
}

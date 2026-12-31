package engine

import (
	"fmt"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

// missingTarget is the gap for a target that does not exist, or nil. It is the
// whole answer, so it reads as one.
func missingTarget(obs []model.Observation) *model.EvidenceGap {
	for _, o := range obs {
		if o.Kind != "target.missing" {
			continue
		}
		t := o.Resource
		text := fmt.Sprintf("%s/%s does not exist", t.Kind, t.Name)
		if t.Kind != "namespace" && t.Namespace != "" {
			text += " in namespace " + t.Namespace
		}
		if similar := analyze.PayloadStrings(o.Payload, "similar"); len(similar) > 0 {
			text += ". Did you mean " + strings.Join(similar, " or ") + "?"
		} else if gone, _ := o.Payload["namespace_missing"].(bool); gone {
			text += ". That namespace does not exist either"
		}
		hpas := analyze.PayloadStrings(o.Payload, "scaled_by")
		if len(hpas) > 0 && !strings.HasSuffix(text, "?") {
			text += "."
		}
		if len(hpas) == 1 {
			text += fmt.Sprintf(" HorizontalPodAutoscaler %s still has it as its target: kubetective investigate hpa/%s -n %s", hpas[0], hpas[0], t.Namespace)
		} else if len(hpas) > 1 {
			text += " These HorizontalPodAutoscalers still have it as their target: " + strings.Join(hpas, ", ")
		}
		return &model.EvidenceGap{Category: model.GapNotFound, Description: text}
	}
	return nil
}

// unreadGaps turns the reads that failed into one gap per kind. broken says that
// something is wrong. Without it, a read that could only explain a failure is
// left out, because it could not have changed the answer.
func unreadGaps(obs []model.Observation, home string, broken bool) []model.EvidenceGap {
	type line struct{ resource, lost, reason string }
	var order []line
	where := map[line][]string{}
	for _, o := range obs {
		if o.Kind != "read.failed" {
			continue
		}
		p := func(k string) string { s, _ := o.Payload[k].(string); return s }
		if need := p("need"); need != "" && !broken || need == "dns" && !slices.ContainsFunc(obs, namesDNS) {
			continue
		}
		l := line{p("resource"), p("lost"), p("reason")}
		if where[l] == nil {
			order = append(order, l)
		}
		if ns := p("in_namespace"); !slices.Contains(where[l], ns) {
			where[l] = append(where[l], ns)
		}
	}
	// One kind can be read for several reasons. It is still one missing right.
	type kind struct{ what, reason string }
	var kinds []kind
	lost := map[kind][]string{}
	for _, l := range order {
		what := l.resource
		if ns := where[l]; !slices.Equal(ns, []string{home}) && !slices.Equal(ns, []string{""}) {
			what += " in " + strings.Join(ns, ", ")
		} else if ns[0] == "" && strings.HasPrefix(l.resource, "pods") || ns[0] == "" && l.resource == "deployments" {
			what += " in all namespaces"
		}
		k := kind{what, l.reason}
		if lost[k] == nil {
			kinds = append(kinds, k)
		}
		lost[k] = append(lost[k], l.lost)
	}
	var out []model.EvidenceGap
	for _, k := range kinds {
		hidden := strings.Join(lost[k], ", ")
		g := model.EvidenceGap{Category: model.GapPermission, Expected: k.what,
			Description: fmt.Sprintf("no permission to read %s. Not checked: %s", k.what, hidden)}
		if k.reason != "" {
			g.Category = model.GapReadFailed
			g.Description = fmt.Sprintf("could not read %s (%s). Not checked: %s", k.what, k.reason, hidden)
		}
		out = append(out, g)
	}
	return out
}

// namesDNS reports a fact that points at name resolution.
func namesDNS(o model.Observation) bool {
	if o.Kind == "log.snippet" {
		if slices.ContainsFunc(analyze.PayloadStrings(o.Payload, "lines"), analyze.LookupFailed) {
			return true
		}
		o.Payload = map[string]any{"message": strings.Join(analyze.PayloadStrings(o.Payload, "lines"), "\n")}
	}
	return (o.Kind == "log.snippet" || o.Kind == "event.recorded") && analyze.DNSFlavored(o)
}

// uniqueGaps drops repeats. Each adaptive round reads again and fails again.
func uniqueGaps(gaps []model.EvidenceGap) []model.EvidenceGap {
	var out []model.EvidenceGap
	for _, g := range gaps {
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

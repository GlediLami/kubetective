package who

import (
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// The owner of a workload is not to blame for a setting that nobody wrote into it. These are
// the settings of the pod that a cause rests on. A rule whose answer is not among them
// rests on something else than the pod spec.
func restsOn(h *model.Hypothesis) []string {
	switch h.Category {
	case model.CatMemory:
		return []string{"memory limit"}
	case model.CatCPU:
		return []string{"cpu limit"}
	case model.CatStorage:
		return []string{"ephemeral-storage limit"}
	case model.CatImage:
		return []string{"image"}
	case model.CatContainerStart:
		switch {
		case strings.Contains(h.Claim, "runAsNonRoot"):
			return []string{"runAsNonRoot"}
		case strings.Contains(h.Claim, "CPU architecture"):
			return []string{"image"}
		}
		return []string{"command", "image"}
	}
	return nil
}

// Injected is the setting behind a cause that the workload does not have, if any.
func Injected(obs []model.Observation, h *model.Hypothesis, at model.ResourceRef, container string) (analyze.Injection, bool) {
	// A full disk, and a volume with its own limit, are no matter of the pod's limits.
	if h.Category == model.CatStorage && !strings.HasPrefix(h.Claim, "Storage limit exceeded: the pod used more ephemeral storage") {
		return analyze.Injection{}, false
	}
	return analyze.Injected(obs, at, container, restsOn(h)...)
}

// container is the one that the cited facts are about, or "" when they name several.
func (v *view) container() string {
	name := ""
	for _, o := range v.facts {
		n, _ := o.Payload["container"].(string)
		switch o.Kind {
		case "container.terminated", "container.waiting":
			if n != "" && name != "" && n != name {
				return ""
			}
			name = n
		}
	}
	return name
}

// InjectedIn is Injected for the top hypothesis of a result.
func InjectedIn(res *api.InvestigationResult, h *model.Hypothesis) (analyze.Injection, bool) {
	v := look(res, h)
	return Injected(res.Observations, h, v.at, v.container())
}

// added answers for a cause that rests on a setting from somewhere else. It is false
// when the workload has the setting itself.
func (v *view) added() (answer, bool) {
	obs := v.res.Observations
	name := v.container()
	owner := analyze.Workload(obs, v.at)
	if m := missingRE.FindStringSubmatch(v.h.Claim); m != nil && analyze.InjectedRef(obs, v.at, m[2], m[3]) {
		return setup("%s does not ask for the %s %s. Something in the cluster adds it to the pods.", owner, m[2], m[3]), true
	}
	i, ok := Injected(obs, v.h, v.at, name)
	return fromInjection(i, owner), ok
}

func fromInjection(i analyze.Injection, owner string) answer {
	switch {
	case i.Field == "container":
		return setup("The container %s is not in the template of %s. Something in the cluster adds it to the pods.", i.Container, owner)
	case i.By != "":
		return setup("%s does not set the %s. It comes from %s.", owner, i.Field, i.Source())
	case i.Changed && i.Field != "image" && i.Field != "command":
		return unclear("The pod has another %s than %s sets. A resize, or something in the cluster, changed it.", i.Field, owner)
	case i.Changed:
		return setup("The pod has another %s than %s sets. Something in the cluster changes it when the pod is made.", i.Field, owner)
	}
	return setup("%s does not set the %s. Something in the cluster adds it to the pods.", owner, i.Field)
}

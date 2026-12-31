package recommend

import (
	"fmt"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

// logFault is the advice when the log says that a password is refused, that two versions
// do not fit, or when the process was killed and the log cannot know why.
func logFault(res *api.InvestigationResult, h *model.Hypothesis, at model.ResourceRef, owner string) string {
	labels := labelsOf(h)
	if k, ok := analyze.KilledFromOutside(res.Observations)[at.String()]; ok && labels["killed"] != "" {
		if k.Why != "" && safeRE.MatchString(k.Node) {
			return "look at the node: kubetective investigate node/" + k.Node
		}
		node := "the node"
		see := ""
		if safeRE.MatchString(k.Node) {
			node, see = "node "+k.Node, ": kubectl describe node "+k.Node
		}
		return fmt.Sprintf("look on %s for what kills %s: its kernel log (journalctl -k) and the agents that run there%s. The log of the application cannot show it", node, owner, see)
	}
	if h.Category != model.CatCrashLoop && h.Category != model.CatJob && labels["call"] == "" && h.Category != model.CatProbe {
		return ""
	}
	pods := []model.ResourceRef{at}
	if h.Category == model.CatJob {
		pods = nil
		for _, o := range res.Observations {
			if o.Kind == "pod.state" && strings.HasPrefix(o.Resource.Name, at.Name+"-") {
				pods = append(pods, o.Resource)
			}
		}
		if owner = "job/" + at.Name; at.Kind == "job" {
			if name, ok := analyze.CronJobOf(at.Name); ok {
				owner = "cronjob/" + name
			}
		}
	}
	for _, pod := range pods {
		if l, ok := analyze.RefusedLogin(res.Observations, pod); ok {
			return passwords(l, owner)
		}
		if c, ok := analyze.ClashOf(res.Observations, pod); ok {
			return fmt.Sprintf("set an image for container %s of %s that has the version the other side needs. It is %s now, and the log says: %q", c.Container, owner, c.Image, analyze.ShortMessage(c.Line, 120))
		}
	}
	return ""
}

func passwords(l analyze.Login, owner string) string {
	none := analyze.SecretRef{}
	mine := fmt.Sprintf("the one that %s uses", owner)
	if l.Own != none {
		mine = fmt.Sprintf("%s takes %s", owner, l.Own)
	}
	other := l.Other
	if other == "" && l.Service != "" {
		other = "service/" + l.Service
	}
	switch {
	case l.Own == none && other == "":
		return fmt.Sprintf("find out where %s gets its password, and compare it with the one that the other side has", owner)
	case l.Own == none:
		return fmt.Sprintf("compare the password that %s uses with the one of %s", owner, other)
	case other == "":
		return fmt.Sprintf("compare the password on both sides: %s, and the other side has its own", mine)
	case l.Theirs == none:
		return fmt.Sprintf("compare the password on both sides: %s, and %s has its own", mine, other)
	case l.Theirs.Secret == l.Own.Secret && l.Theirs.Key == l.Own.Key:
		return fmt.Sprintf("make both sides use the same password: %s, and %s takes %s. Both name the same key, so one side still has an older value. Most databases keep the password of their first start, so change it in the database too", mine, other, l.Theirs)
	}
	return fmt.Sprintf("compare the password on both sides: %s, and %s takes %s", mine, other, l.Theirs)
}

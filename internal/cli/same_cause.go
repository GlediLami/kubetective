package cli

import (
	"regexp"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/internal/together"
	"github.com/GlediLami/kubetective/pkg/api"
)

// cause is what a verdict blames, without the words that change by themselves. The
// sentence of a verdict names the pod of the moment and the state it is in just now.
type cause struct {
	what  string
	state string // of the pod behind a service
}

func causeOf(res *api.InvestigationResult) cause {
	if res == nil {
		return cause{}
	}
	top := score.Top(res.Hypotheses)
	if top == nil {
		return cause{}
	}
	claim := top.Claim
	switch top.Category {
	case model.CatImage:
		// The kubelet has another text for each try and for the time in between.
		if c := together.Of(res); c != nil {
			return cause{what: c.Key() + " " + c.Problem}
		}
	case model.CatNode, model.CatNodeDown, model.CatStorage:
		claim, _, _ = strings.Cut(claim, ". ") // then come the effects
	case model.CatUpstream:
		if g := behindRE.FindStringSubmatch(claim); g != nil {
			return cause{steady(g[1]), g[2]}
		}
	}
	return cause{what: steady(claim)}
}

// same reports whether two verdicts blame the same. A crash loop waits, runs and
// ends, so its state says little. Out of memory and an error are two reasons, although
// both of them turn into CrashLoopBackOff.
func (c cause) same(o cause) bool {
	if c.what != o.what || c.state == o.state {
		return c.what == o.what
	}
	return slices.ContainsFunc(turns, func(states []string) bool {
		return slices.Contains(states, state(c.state)) && slices.Contains(states, state(o.state))
	})
}

// turns are states of a pod that follow each other while nothing changes.
var turns = [][]string{
	{"ErrImagePull", "ImagePullBackOff"},
	{"CrashLoopBackOff", "NotReady", "Error", "Completed", "exit code"},
	{"CrashLoopBackOff", "OOMKilled"},
	{"CrashLoopBackOff", "RunContainerError"},
	{"CrashLoopBackOff", "StartError"},
	{"CrashLoopBackOff", "ContainerCannotRun"},
}

func state(s string) string {
	if strings.HasPrefix(s, "exit code ") {
		return "exit code"
	}
	return s
}

var (
	behindRE = regexp.MustCompile(`^(.*) \(pod \S+: (.+)\)$`)

	// Kubernetes makes the ends of pod names from these letters and digits.
	podRE     = regexp.MustCompile(`\bpod/\S*[a-z0-9]|\bpod [a-z0-9.]+-[a-z0-9.-]*[a-z0-9]|-[bcdfghjklmnpqrstvwxz2456789]{6,10}-[bcdfghjklmnpqrstvwxz2456789]{5}\b`)
	hashRE    = regexp.MustCompile(`\b(?:sha256:)?[0-9a-f]{12,64}\b`)
	stampRE   = regexp.MustCompile(`\b(?:\d{4}-\d\d-\d\d[T ])?\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z| UTC)?\b`)
	percentRE = regexp.MustCompile(`\d+(?:\.\d+)?%`)
	countRE   = regexp.MustCompile(`×\d+|\b\d+(?: of |/)\d+\b|\b\d+(?:\.\d+)?(?:ms|s|m|h|d| (?:second|minute|hour|day|time|restart|pod|replica|node|error|run|attempt)s?)\b`)
)

// steady is a sentence without pod names, hashes, times, ages and counts. Ports, exit
// codes and sizes stay, because another one is another cause.
func steady(s string) string {
	for _, re := range []*regexp.Regexp{stampRE, podRE, hashRE, percentRE, countRE} {
		s = re.ReplaceAllString(s, "#")
	}
	return strings.Join(strings.Fields(s), " ")
}

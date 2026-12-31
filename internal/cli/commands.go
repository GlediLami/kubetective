package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/diag"
	"github.com/GlediLami/kubetective/pkg/api"
)

// commandRE finds the commands in our own texts that talk to a cluster.
var commandRE = regexp.MustCompile(`\b(?:kubectl (?:api-resources|describe|get|logs|rollout|top|uncordon)|kubetective (?:action|changes|doctor|investigate|scan|upgrade-check))\b`)

// flags are what a printed command needs to reach this cluster. They are empty when
// a plain kubectl reaches it too. A command without them would ask the wrong
// cluster, and a healthy one there looks like a fix that worked.
func (c clusterChoice) flags() string {
	if c.kubeconfig != "" && !isDefaultKubeconfig(c.kubeconfig) {
		return c.kubectlFlags()
	}
	if now, err := k8scollect.ResolveContext("", ""); c.context == "" || err == nil && now == c.context {
		return ""
	}
	return " --context " + shellQuote(c.context)
}

func isDefaultKubeconfig(path string) bool {
	if env := os.Getenv("KUBECONFIG"); env != "" {
		return path == env
	}
	home, err := os.UserHomeDir()
	return err == nil && path == filepath.Join(home, ".kube", "config")
}

// inCommands puts the flags into every command of a text for the terminal. Texts
// that leave the machine keep the plain commands: a context means nothing on
// another one, and its name can hold an account.
func (c clusterChoice) inCommands(text string) string {
	flags := c.flags()
	if flags == "" {
		return text
	}
	return commandRE.ReplaceAllStringFunc(text, func(cmd string) string {
		if cmd[:len("kubectl")] == "kubectl" {
			return "kubectl" + flags + cmd[len("kubectl"):]
		}
		return cmd + flags // its flags belong to the command, and not in front of it
	})
}

// forTerminal is the result with commands that reach this cluster.
func (c clusterChoice) forTerminal(res *api.InvestigationResult) *api.InvestigationResult {
	out := *res
	out.Check = c.inCommands(res.Check)
	out.Recommendations, out.EvidenceGaps = slices.Clone(res.Recommendations), slices.Clone(res.EvidenceGaps)
	for i := range out.Recommendations {
		out.Recommendations[i].Action = c.inCommands(out.Recommendations[i].Action)
	}
	for i := range out.EvidenceGaps {
		out.EvidenceGaps[i].Description = c.inCommands(out.EvidenceGaps[i].Description)
	}
	return &out
}

func (c clusterChoice) inReport(rep *diag.Report) {
	for i := range rep.Checks {
		rep.Checks[i].Detail = c.inCommands(rep.Checks[i].Detail)
	}
}

// hint is an error whose text names commands for this cluster.
type hint struct {
	error
	text string
}

func (h hint) Error() string { return h.text }
func (h hint) Unwrap() error { return h.error }

func (c clusterChoice) inError(err error) error { return hint{err, c.inCommands(err.Error())} }

var derivedID = regexp.MustCompile(`^cluster-[0-9a-f]{16}$`)

// namedCluster is the id of a record when somebody chose it, or "". The derived one
// is a hash and tells a reader nothing.
func namedCluster(id string) string {
	if id == "unknown" || derivedID.MatchString(id) {
		return ""
	}
	return id
}

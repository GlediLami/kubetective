package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

// clusterChoice is the cluster that a command talks to, with the settings that
// belong to it.
type clusterChoice struct {
	kubeconfig string // empty means the loading rules of kubectl
	context    string // empty only inside a pod, or without any kubeconfig
	settings   config.Settings
}

// chooseCluster is the one place that decides which cluster a command uses:
// the flag, then KUBETECTIVE_CONTEXT, then the settings file, then the current
// context of the kubeconfig. The connection, the settings profile and the names
// in the output must all come from here. When they were decided apart, a command
// could read the settings of one cluster and ask another.
//
// On an error the settings are still those of the name that was asked for.
func chooseCluster(kubeconfig, kubeCtx string) (clusterChoice, error) {
	name := config.FirstNonEmpty(kubeCtx, os.Getenv("KUBETECTIVE_CONTEXT"), currentSettings.Context)
	c := clusterChoice{settings: currentSettings.ForContext(name)}
	c.kubeconfig = kubeconfigPath(kubeconfig, c.settings)
	var err error
	if c.context, err = k8scollect.ResolveContext(c.kubeconfig, name); err != nil || name != "" || c.context == "" {
		return c, err
	}
	// The current context has a profile too, which can name another file.
	c.settings = currentSettings.ForContext(c.context)
	c.kubeconfig = kubeconfigPath(kubeconfig, c.settings)
	c.context, err = k8scollect.ResolveContext(c.kubeconfig, c.context)
	return c, err
}

// kubeconfigPath follows the same order: flag, KUBECONFIG, settings.
func kubeconfigPath(flag string, st config.Settings) string {
	if flag != "" {
		return flag
	}
	if os.Getenv("KUBECONFIG") != "" {
		return "" // it can list several files, which only the loading rules can read
	}
	if rest, ok := strings.CutPrefix(st.Kubeconfig, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return st.Kubeconfig
}

// settingsFor returns the settings of the cluster that cmd will use. A wrong
// context is not an error here, because not every command needs a cluster.
func settingsFor(cmd *cobra.Command) config.Settings {
	if len(currentSettings.Clusters) == 0 {
		return currentSettings // the same for every cluster
	}
	flag := func(name string) string {
		if f := cmd.Flags().Lookup(name); f != nil {
			return f.Value.String()
		}
		return ""
	}
	c, _ := chooseCluster(flag("kubeconfig"), flag("context"))
	return c.settings
}

// homeNamespace is the namespace to use when none is given: the one in the
// settings, then the one of the context, like kubectl.
func (c clusterChoice) homeNamespace() string {
	return config.FirstNonEmpty(c.settings.Namespace, k8scollect.ContextNamespace(c.kubeconfig, c.context))
}

// withNamespace fills in a missing namespace. Bare arguments and the alerts of
// Slack and PagerDuty often have none, and ".../namespaces//deployments/x" finds nothing.
func (c clusterChoice) withNamespace(target model.ResourceRef) model.ResourceRef {
	if kind := model.CanonicalKind(target.Kind); target.Namespace == "" && kind != "namespace" && kind != "node" {
		target.Namespace = c.homeNamespace()
	}
	return target
}

// investigator does the same for the requests of the REST API and of MCP.
func (c clusterChoice) investigator(inv api.Investigator) api.Investigator {
	return investigatorFunc(func(ctx context.Context, req *api.InvestigationRequest) (*api.InvestigationResult, error) {
		req.Target = c.withNamespace(req.Target)
		res, err := inv.Investigate(ctx, req)
		if res != nil {
			res.Meta.Cluster = c.publicName()
		}
		return res, err
	})
}

// connection is a client, and what the address of its API server says.
type connection struct {
	client kubernetes.Interface
	id     string // a hash of the address
	shared bool   // other clusters can be behind the same address
}

func (c clusterChoice) connect() (connection, error) {
	client, cfg, err := k8scollect.Client(c.kubeconfig, c.context)
	if err != nil {
		return connection{}, fmt.Errorf("connect to cluster: %w", err)
	}
	return connection{client, k8scollect.ClusterID(cfg), k8scollect.SharedAddress(cfg)}, nil
}

// namedID is the cluster id that the user set, or empty.
func (c clusterChoice) namedID() string {
	return config.FirstNonEmpty(os.Getenv("KUBETECTIVE_CLUSTER_ID"), c.settings.ClusterID)
}

// name is what people call the cluster: the id they set, or the context. The
// derived id is a hash and tells a reader nothing.
func (c clusterChoice) name() string { return config.FirstNonEmpty(c.namedID(), c.context) }

// publicName is the name for a text that leaves the machine, or "".
func (c clusterChoice) publicName() string {
	return report.ClusterName(model.ResultMeta{Cluster: c.name(), ClusterByContext: c.namedID() == ""})
}

// headline says in a channel which cluster a scan is about.
func (c clusterChoice) headline() string {
	if name := c.publicName(); name != "" {
		return "Cluster: " + name + "\n"
	}
	return ""
}

// describe names the cluster for somebody who is about to change it.
func (c clusterChoice) describe(id string) string {
	id = config.FirstNonEmpty(c.namedID(), id)
	if c.context == "" {
		return id + " (in-cluster)"
	}
	return fmt.Sprintf("%s (context %s)", id, c.context)
}

// kubectlFlags make a printed kubectl command reach the same cluster.
func (c clusterChoice) kubectlFlags() string {
	s := ""
	if c.kubeconfig != "" {
		s += " --kubeconfig " + shellQuote(c.kubeconfig)
	}
	if c.context != "" {
		s += " --context " + shellQuote(c.context)
	}
	return s
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sameCluster compares the address of the cluster that is about to change with
// the one that the incident was recorded on, without asking either. The recorded
// id is the derived one, or the one the user had set. What cannot be checked
// gives a note instead of an error.
func (c clusterChoice) sameCluster(recorded string, conn connection) (note string, err error) {
	switch recorded {
	case "", "unknown":
		return "this incident does not say on which cluster it was recorded", nil
	case conn.id:
		if conn.shared {
			return "only the address of the cluster was compared, and another cluster can have the same one (it is local, or the kubeconfig sets a tls-server-name or a proxy-url)", nil
		}
		return "", nil
	case c.namedID():
		return "the cluster id " + recorded + " is one that you set, so the address of the cluster was not compared", nil
	}
	return "", fmt.Errorf("this incident was recorded on cluster %s, and the chosen cluster is %s. Choose the right one with --context", recorded, c.describe(conn.id))
}

// checkCluster is sameCluster, and it asks the cluster for its UID. With the same
// UID there is nothing left to note.
func (c clusterChoice) checkCluster(ctx context.Context, recorded model.IncidentMeta, conn connection) (note string, err error) {
	if note, err = c.sameCluster(recorded.ClusterID, conn); err != nil || recorded.ClusterUID == "" {
		return note, err
	}
	switch k8scollect.ClusterUID(ctx, conn.client) {
	case "":
		return note, nil
	case recorded.ClusterUID:
		return "", nil
	}
	return "", fmt.Errorf("this incident was recorded on another cluster than %s. The UIDs of their kube-system namespaces differ. Choose the right one with --context", c.describe(conn.id))
}

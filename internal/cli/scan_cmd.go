package cli

import (
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/scan"
)

func newScanCmd() *cobra.Command {
	var (
		namespace, format, kubeconfig, kubeCtx, prometheusURL, lokiURL, gitRepo string

		since time.Duration
		max   int
	)
	cmd := &cobra.Command{
		Use:   "scan",
		Short: "Rank everything that is broken right now",
		Long: `Lists the pods of the cluster (or of one namespace), investigates one pod per
broken workload, and ranks the results. A workload that fails because of another
one is ranked below it. Read-only, and no incident records are written.`,
		Example: `  kubetective scan
  kubetective scan -n prod --format=markdown`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			collectors, client, _, err := buildLiveCollectors(kubeconfig, config.FirstNonEmpty(kubeCtx, os.Getenv("KUBETECTIVE_CONTEXT")), prometheusURL, gitRepo, lokiURL)
			if err != nil {
				return err
			}
			res, err := scan.Run(cmd.Context(), client, newEngine(collectors...), scan.Options{Namespace: namespace, Since: since, Max: max})
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			switch format {
			case "json":
				return renderJSON(w, res)
			case "markdown":
				res.Markdown(w, report.Escape)
			default:
				res.Text(w)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "kubernetes namespace (default: all namespaces)")
	cmd.Flags().DurationVar(&since, "since", 30*time.Minute, "how far back a restart or an event still counts")
	cmd.Flags().IntVar(&max, "max", 20, "most workloads to investigate")
	cmd.Flags().StringVar(&format, "format", "text", formatHelp)
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "path to kubeconfig (default: KUBECONFIG or ~/.kube/config)")
	cmd.Flags().StringVar(&kubeCtx, "context", "", "kubeconfig context to use")
	cmd.Flags().StringVar(&prometheusURL, "prometheus-url", "", "Prometheus base URL (or KUBETECTIVE_PROMETHEUS env)")
	cmd.Flags().StringVar(&lokiURL, "loki-url", "", "Grafana Loki base URL (or KUBETECTIVE_LOKI_URL env)")
	cmd.Flags().StringVar(&gitRepo, "git-repo", "", "path to the manifests git checkout (or KUBETECTIVE_GIT_REPO env)")
	return cmd
}

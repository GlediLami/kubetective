package cli

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/reply"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/scan"
)

func newScanCmd() *cobra.Command {
	var (
		namespace, format, kubeconfig, kubeCtx, prometheusURL, lokiURL, gitRepo, statePath string

		since time.Duration
		max   int
		slack bool
		all   bool

		noLogs    bool
		slackLogs bool
	)
	cmd := &cobra.Command{
		Use:   "scan",
		Short: "Rank everything that is broken right now",
		Long: `Lists what is broken in the cluster (or in one namespace), investigates one pod
per broken workload, and ranks the results. It also finds workloads that cannot
create pods, load balancers without an address, failed Jobs and deletions that do
not finish. A workload that fails because of another one is ranked below it.
Read-only, and no incident records are written.

It also finds updates of Flux and Argo CD that did not go in, and custom resources
that their operator calls not ready. When a broken workload is the reason, they are
listed with it. scan.conditions and scan.ignore_kinds in kubetective.yaml change
which custom resources count.

Below that it lists risks: admission webhooks that cannot answer and so can stop
new pods, and cert-manager certificates that are not renewed in time. A risk is
not counted as broken, and it does not change the exit code.

Without -n it scans all namespaces. If this account may not do that, it scans the
namespace of the current context and says so. With -A it fails instead, which is
what a scheduled scan of a whole cluster should do.

With --state, a scan reports only problems that an earlier scan with the same
file did not report. A problem that was gone for an hour counts as new again. Use
one file per cluster and namespace. deploy/scheduled-scan.yaml runs this on a schedule.`,
		Example: `  kubetective scan
  kubetective scan -n prod --format=markdown
  kubetective scan --state ~/.kubetective/prod-scan.json --slack`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			choice, err := chooseCluster(kubeconfig, kubeCtx)
			if err != nil {
				return fmt.Errorf("connect to cluster: %w", err)
			}
			custom, err := scanConditions(choice.settings.Scan)
			if err != nil {
				return err
			}
			poster := reply.New(replyConfig(choice.settings))
			if slack && (poster.SlackToken == "" || poster.SlackChannel == "") {
				return errors.New("--slack needs KUBETECTIVE_SLACK_TOKEN and KUBETECTIVE_SLACK_CHANNEL, see docs/alerts.md")
			}
			var state *scan.State
			if statePath != "" {
				var err error
				if state, err = scan.LoadState(statePath); err != nil {
					return err
				}
			}
			fallback := ""
			if !all {
				fallback = choice.homeNamespace()
			}
			collectors, client, _, err := buildLiveCollectors(kubeconfig, kubeCtx, prometheusURL, gitRepo, lokiURL)
			if err != nil {
				return err
			}
			res, err := scan.Run(cmd.Context(), client, newEngine(collectors...), scan.Options{Dynamic: dynamicOf(collectors), CertPercent: certPercentOf(collectors), Namespace: namespace, Fallback: fallback, Since: since, Max: max, NoLogs: noLogs, State: state, Custom: custom})
			if err != nil {
				return choice.inError(err)
			}
			w := cmd.OutOrStdout()
			switch format {
			case "json":
				if err := renderJSON(w, res); err != nil {
					return err
				}
			case "markdown":
				res.Markdown(w, report.Escape)
			default:
				var text bytes.Buffer
				res.Text(&text)
				fmt.Fprint(w, choice.inCommands(text.String()))
			}
			if slack && res.WorthPosting() {
				if err := poster.Post(cmd.Context(), choice.headline()+slackText(res, slackLogs)); err != nil {
					return err // the state is not saved, so the next scan reports them again
				}
			}
			if state != nil {
				return state.Save(statePath)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "kubernetes namespace (default: all namespaces)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "scan all namespaces, and fail when that is not allowed")
	cmd.MarkFlagsMutuallyExclusive("namespace", "all-namespaces")
	cmd.Flags().DurationVar(&since, "since", 30*time.Minute, "how far back a restart or an event still counts")
	cmd.Flags().IntVar(&max, "max", 20, "most workloads to investigate")
	cmd.Flags().BoolVar(&noLogs, "no-logs", false, "do not read the logs of the investigated pods. The causes are less exact then")
	cmd.Flags().StringVar(&statePath, "state", "", "report only problems that are not in this file yet, and update it")
	cmd.Flags().BoolVar(&slack, "slack", false, "also post the result to Slack when something is broken or at risk (needs a token and a channel, see docs/alerts.md)")
	cmd.Flags().BoolVar(&slackLogs, "slack-logs", false, "with --slack, let a cause in the channel quote a line of the application log")
	cmd.Flags().StringVar(&format, "format", "text", formatHelp)
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "path to kubeconfig (default: KUBECONFIG or ~/.kube/config)")
	cmd.Flags().StringVar(&kubeCtx, "context", "", "kubeconfig context to use")
	cmd.Flags().StringVar(&prometheusURL, "prometheus-url", "", "Prometheus base URL (or KUBETECTIVE_PROMETHEUS env)")
	cmd.Flags().StringVar(&lokiURL, "loki-url", "", "Grafana Loki base URL (or KUBETECTIVE_LOKI_URL env)")
	cmd.Flags().StringVar(&gitRepo, "git-repo", "", "path to the manifests git checkout (or KUBETECTIVE_GIT_REPO env)")
	return cmd
}

// slackText is what a channel gets. A channel has other readers than the log of
// an application, so a quote from the log needs a yes.
func slackText(res *scan.Result, logs bool) string {
	if !logs {
		res = res.WithoutLogs()
	}
	var text bytes.Buffer
	res.Shared().Text(&text)
	return text.String()
}

// scanConditions reads the part of the settings about custom resources.
func scanConditions(s config.ScanSettings) (scan.Conditions, error) {
	c := scan.Conditions{Bad: s.Conditions, Ignore: s.IgnoreKinds}
	if s.Grace != "" {
		d, err := time.ParseDuration(s.Grace)
		if err != nil || d <= 0 {
			return c, fmt.Errorf("scan.grace: %q is no duration such as 10m", s.Grace)
		}
		c.Grace = d
	}
	return c, c.Check()
}

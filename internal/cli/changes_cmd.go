package cli

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/dynamic"

	"github.com/GlediLami/kubetective/internal/changes"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/reply"
	"github.com/GlediLami/kubetective/internal/report"
)

func newChangesCmd() *cobra.Command {
	var (
		namespace, format, kubeconfig, kubeCtx, around, page string

		since      time.Duration
		limit      int
		all, slack bool
	)
	cmd := &cobra.Command{
		Use:   "changes",
		Short: "List what changed in the cluster in the last hours",
		Long: `Lists what changed in the cluster or in one namespace: new versions of
workloads with what differs, syncs of Flux and Argo CD, scaling, nodes that
joined, left or were cordoned, webhooks, network policies, quotas and custom
resource definitions. The newest change comes first.

With --around, it lists what changed before and after a time, from old to new.

This is a list and no verdict. It reads what the cluster still knows, so it has
holes, and every list names them. An environment variable is named without its
value, and ConfigMaps and Secrets are not read. Read-only.`,
		Example: `  kubetective changes
  kubetective changes -n prod --since=24h
  kubetective changes --around=14:05 --since=30m`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			if cmd.Flags().Changed("since") && since <= 0 {
				return errors.New("--since must be longer than 0")
			}
			if slack && limit > changes.DefaultLimit {
				return fmt.Errorf("--slack posts at most %d changes, so use a smaller --limit", changes.DefaultLimit)
			}
			opt := changes.Options{Namespace: namespace, Since: since, Limit: limit, Page: page, Now: time.Now()}
			if around != "" {
				var err error
				if opt.Around, err = changes.ParseTime(around, opt.Now); err != nil {
					return err
				}
			}
			if err := opt.Check(); err != nil {
				return err
			}
			choice, err := chooseCluster(kubeconfig, kubeCtx)
			if err != nil {
				return fmt.Errorf("connect to cluster: %w", err)
			}
			poster := reply.New(replyConfig(choice.settings))
			if slack && (poster.SlackToken == "" || poster.SlackChannel == "") {
				return errors.New("--slack needs KUBETECTIVE_SLACK_TOKEN and KUBETECTIVE_SLACK_CHANNEL, see docs/alerts.md")
			}
			client, cfg, err := k8scollect.Client(choice.kubeconfig, choice.context)
			if err != nil {
				return fmt.Errorf("connect to cluster: %w", err)
			}
			if dyn, derr := dynamic.NewForConfig(cfg); derr == nil {
				opt.Dynamic = dyn
			}
			if !all {
				opt.Fallback = choice.homeNamespace()
			}
			res, err := changes.List(cmd.Context(), client, opt)
			if err != nil {
				return choice.inError(err)
			}
			w := textOut(cmd)
			switch format {
			case "json":
				if err := renderJSON(w, res); err != nil {
					return err
				}
			case "markdown":
				res.Shared().Markdown(w, report.Escape)
			default:
				var text bytes.Buffer
				res.Text(&text)
				fmt.Fprint(w, choice.inCommands(report.Visible(text.String())))
			}
			if slack {
				var text bytes.Buffer
				res.Shared().Text(&text)
				return poster.Post(cmd.Context(), choice.headline()+report.Visible(text.String()))
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "kubernetes namespace (default: all namespaces)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "read all namespaces, and fail when that is not allowed")
	cmd.MarkFlagsMutuallyExclusive("namespace", "all-namespaces")
	cmd.Flags().DurationVar(&since, "since", 0, "how far back (default 3h). With --around, how far before and after (default 1h)")
	cmd.Flags().StringVar(&around, "around", "", "list the changes around this time: 14:05 or \"2026-10-01 14:05\" in UTC, or with a zone 2026-10-01T14:05:00+02:00")
	cmd.Flags().IntVar(&limit, "limit", changes.DefaultLimit, fmt.Sprintf("changes on one page, at most %d", changes.MaxLimit))
	cmd.Flags().StringVar(&page, "page", "", "the next page, with the value that the page before printed")
	cmd.MarkFlagsMutuallyExclusive("page", "around")
	cmd.MarkFlagsMutuallyExclusive("page", "since")
	cmd.Flags().BoolVar(&slack, "slack", false, "also post the list to Slack (needs a token and a channel, see docs/alerts.md)")
	cmd.Flags().StringVar(&format, "format", "text", formatHelp)
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "path to kubeconfig (default: KUBECONFIG or ~/.kube/config)")
	cmd.Flags().StringVar(&kubeCtx, "context", "", "kubeconfig context to use")
	return cmd
}

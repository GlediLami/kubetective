package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/server"
	"github.com/GlediLami/kubetective/internal/upgrade"
)

func newUpgradeCheckCmd() *cobra.Command {
	var format, kubeconfig, kubeCtx, exitAt string
	var opt upgrade.Options
	cmd := &cobra.Command{
		Use:   "upgrade-check [node/NAME]",
		Short: "Say what will block or hurt when nodes are drained for an upgrade",
		Long: `Looks at the pods on the nodes of a cluster, of a pool (--selector) or of one node,
and says what happens when these nodes are drained one after the other. Read-only:
it drains and evicts nothing.

  blocks  the drain waits until somebody acts, such as a disruption budget that
          never allows an eviction
  hurts   the drain goes on, and something is lost, down or refused, such as a pod
          without a controller or a pod that fits on no other node
  note    good to know, such as a workload with one replica

It reports what the objects prove and does not play the upgrade through. The end of
the answer names what was not checked. It reads the whole cluster, so an account for
one namespace cannot use it.

With --exit-code it returns 2 when something blocks (or hurts, with
--exit-code=hurts), 3 when it cannot tell, and 0 otherwise.`,
		Example: `  kubetective upgrade-check
  kubetective upgrade-check node/worker-1
  kubetective upgrade-check --selector pool=general --to 1.35 --exit-code`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			level := upgrade.Level(exitAt)
			if exitAt != "" && level != upgrade.Blocks && level != upgrade.Hurts {
				return fmt.Errorf("invalid --exit-code %q (want blocks or hurts)", exitAt)
			}
			if err := checkFormat(format); err != nil {
				return err
			}
			if len(args) == 1 {
				kind, name, ok := strings.Cut(args[0], "/")
				if !ok || name == "" || kind != "node" && kind != "nodes" && kind != "no" {
					return fmt.Errorf("target %q: want node/NAME, or --selector for a pool", args[0])
				}
				opt.Node = name
			}
			err := func() error {
				choice, err := chooseCluster(kubeconfig, kubeCtx)
				if err != nil {
					return fmt.Errorf("connect to cluster: %w", err)
				}
				_, client, _, err := buildLiveCollectors(kubeconfig, kubeCtx, "", "", "")
				if err != nil {
					return err
				}
				opt.Metrics = upgrade.APIMetrics(client)
				res, err := upgrade.Run(cmd.Context(), client, opt)
				if err != nil {
					return choice.inError(err)
				}
				if err := renderUpgrade(cmd.OutOrStdout(), format, choice, res); err != nil {
					return err
				}
				return upgradeExit(res, level)
			}()
			var done *exitError
			if err == nil || exitAt == "" || errors.As(err, &done) {
				return err
			}
			return &exitError{code: exitFailed, err: err}
		},
	}
	cmd.Flags().StringVarP(&opt.Selector, "selector", "l", "", "only nodes with these labels, such as pool=general")
	cmd.Flags().StringVar(&opt.To, "to", "", "the Kubernetes version after the upgrade, such as 1.35 (default: the next minor version)")
	cmd.Flags().StringVar(&exitAt, "exit-code", "", "exit 2 when something reaches this level (blocks, hurts), 3 when it cannot tell, 0 otherwise")
	cmd.Flags().Lookup("exit-code").NoOptDefVal = string(upgrade.Blocks)
	cmd.Flags().StringVar(&format, "format", "text", formatHelp)
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "path to kubeconfig (default: KUBECONFIG or ~/.kube/config)")
	cmd.Flags().StringVar(&kubeCtx, "context", "", "kubeconfig context to use")
	return cmd
}

func renderUpgrade(w io.Writer, format string, choice clusterChoice, res *upgrade.Result) error {
	switch format {
	case "json":
		return renderJSON(w, res)
	case "markdown":
		res.Markdown(w, report.Escape)
	default:
		var text bytes.Buffer
		res.Text(&text)
		fmt.Fprint(w, choice.inCommands(text.String()))
	}
	return nil
}

// upgradeExit is the answer for a pipeline. "Could not look" must not pass as good.
func upgradeExit(res *upgrade.Result, level upgrade.Level) error {
	if level == "" {
		return nil
	}
	if res.Reaches(level) {
		return &exitError{code: exitVerdict}
	}
	if blind := res.Blind(level); len(blind) > 0 {
		return &exitError{code: exitFailed, err: fmt.Errorf("not enough was read to say that nothing %s: %s", level, strings.Join(blind, ", "))}
	}
	return nil
}

func upgradeChecker(client kubernetes.Interface) func(context.Context, server.UpgradeRequest) (any, error) {
	return func(ctx context.Context, req server.UpgradeRequest) (any, error) {
		return upgrade.Run(ctx, client, upgrade.Options{Node: req.Node, Selector: req.Selector, To: req.To, Metrics: upgrade.APIMetrics(client)})
	}
}

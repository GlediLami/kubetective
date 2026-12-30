package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/scenarios"
)

type demo struct{ name, dir, about string }

var demos = []demo{
	{"commit", "live-commit-lowers-memory", "a pod is OOMKilled, and a commit is the reason"},
	{"config", "missing-configmap-key", "a pod never starts, because a key is missing in its ConfigMap"},
	{"upstream", "upstream-two-hops", "a frontend fails, and the cause is two services away"},
}

func newDemoCmd() *cobra.Command {
	var format string
	var details bool
	var help strings.Builder
	names := make([]string, 0, len(demos))
	for _, d := range demos {
		fmt.Fprintf(&help, "  %-10s %s\n", d.name, d.about)
		names = append(names, d.name)
	}
	cmd := &cobra.Command{
		Use:   "demo [" + strings.Join(names, "|") + "]",
		Short: "See a real report without a cluster",
		Long: `Runs the engine over an incident that ships inside the binary. No cluster, no
configuration and no network, and nothing is written to disk. This is the same
analysis a live investigation runs, not a stored answer.

` + help.String(),
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		ValidArgs: names,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			d := demos[0]
			for _, x := range demos {
				if len(args) == 1 && x.name == args[0] {
					d = x
				}
			}
			f, err := scenarios.Demo.Open(d.dir + "/record.jsonl")
			if err != nil {
				return err
			}
			defer f.Close()
			inc, err := record.Read(f, d.name)
			if err != nil {
				return err
			}
			res, err := replay(cmd.Context(), inc)
			if err != nil {
				return err
			}
			// Notes go to stderr, so --format=json stays valid JSON.
			fmt.Fprintf(cmd.ErrOrStderr(), "Demo: %s.\n\n", d.about)
			if err := render(cmd.OutOrStdout(), format, details, res); err != nil {
				return err
			}
			var others []string
			for _, n := range names {
				if n != d.name {
					others = append(others, "kubetective demo "+n)
				}
			}
			if !details && format == "text" {
				fmt.Fprintf(cmd.ErrOrStderr(), "\nAll the evidence: kubetective demo %s --details", d.name)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "\nMore: %s\nYour cluster (read-only): kubetective scan\n", strings.Join(others, ", "))
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "text", formatHelp)
	cmd.Flags().BoolVar(&details, "details", false, detailsHelp)
	return cmd
}

package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GlediLami/kubetective/internal/analyze/custom"
)

func newRulesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rules",
		Short: "Check your own rules",
		Long: `A rule names the facts of an incident and the cause they stand for. Load your
rules with --rules, KUBETECTIVE_RULES or "rules:" in kubetective.yaml.
docs/rules.md explains the format.`,
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "check <file or directory>",
		Short: "Check rules without running them",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rules, err := custom.Load(args[0])
			if err != nil {
				return err
			}
			for _, r := range rules {
				fmt.Fprintf(cmd.OutOrStdout(), "ok  %-30s %s\n", r.RuleID, r.Title)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%d rule(s). Try them on a record: kubetective replay <incident-id> --rules %s\n", len(rules), args[0])
			return nil
		},
	}, &cobra.Command{
		Use:   "kinds",
		Short: "List the kinds of facts a rule can use",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), strings.Join(custom.Kinds, "\n"))
			fmt.Fprintln(cmd.OutOrStdout(), "\nTo see the fields, open a record in ~/.kubetective/incidents/, one fact per line.")
			return nil
		},
	})
	return cmd
}

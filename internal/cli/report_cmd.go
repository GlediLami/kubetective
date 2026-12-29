package cli

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GlediLami/kubetective/internal/engine"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/redact"
	"github.com/GlediLami/kubetective/pkg/api"
)

const (
	newIssueURL = "https://github.com/GlediLami/kubetective/issues/new"
	// maxCause keeps the link short enough for a browser and for GitHub.
	maxCause = 1000
)

func newReportCmd() *cobra.Command {
	var cause, outFile string
	var force bool
	cmd := &cobra.Command{
		Use:   "report <incident-id|path>",
		Short: "Report a wrong answer, without the names in it",
		Long: `Prepares a bug report for an incident that KubeTective got wrong.

It writes a copy of the recording without names, addresses and secrets, and
prints a link to a GitHub issue that is already filled in. Nothing is sent. You
read the file, open the link and attach the file yourself.

  kubetective report incident-1754575200-checkout --cause "the database disk was full"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if n := len([]rune(cause)); n > maxCause {
				return fmt.Errorf("--cause has %d characters, the limit is %d", n, maxCause)
			}
			src, store := args[0], record.NewDefaultStore()
			if strings.ContainsAny(src, "/\\") {
				store = record.NewStore(filepath.Dir(src))
				src = strings.TrimSuffix(filepath.Base(src), ".jsonl")
			}
			inc, err := store.Load(src)
			if err != nil {
				return fmt.Errorf("load %s: %w", args[0], err)
			}
			if len(inc.Observations) == 0 {
				return errors.New("this recording holds no facts, so there is nothing to report")
			}
			before, err := replay(cmd.Context(), inc)
			if err != nil {
				return err
			}
			clean, rep := redact.New(redact.Options{}).Incident(inc)
			after, err := replay(cmd.Context(), clean)
			if err != nil {
				return err
			}

			// The id of an incident holds the name of the workload, so neither the
			// file name nor the record may carry it.
			clean.ID = "report"
			dest := outFile
			if dest == "" {
				// GitHub takes .txt attachments, it does not list .jsonl.
				dest = "kubetective-report.jsonl.txt"
			}
			if err := writeReport(clean, dest, force); err != nil {
				return err
			}

			w := cmd.OutOrStdout()
			fmt.Fprint(w, rep.String())
			if a, b := verdictOf(before), verdictOf(after); a != b {
				fmt.Fprintf(w, "\nNote: without the names the answer is %q and no longer %q. Say so in the report.\n", b, a)
			}
			fmt.Fprintf(w, "\n1. Read %s. Names are replaced, but the wording of logs, events and commit messages stays.\n", dest)
			fmt.Fprintf(w, "2. Open this link. The issue is public:\n\n   %s\n\n", issueLink(before, cause))
			fmt.Fprintf(w, "3. Attach the file and submit. Nothing has been sent so far.\n")
			return nil
		},
	}
	cmd.Flags().StringVar(&cause, "cause", "", "what really caused the incident (goes into the public issue as you write it)")
	cmd.Flags().StringVar(&outFile, "out", "", "file to write (default kubetective-report.jsonl.txt)")
	cmd.Flags().BoolVar(&force, "force", false, "overwrite the file if it exists")
	return cmd
}

func writeReport(inc *model.Incident, dest string, force bool) error {
	if _, err := os.Stat(dest); err == nil && !force {
		return fmt.Errorf("%s already exists (pass --force to overwrite)", dest)
	}
	// The store names files after the incident, so it writes next to the
	// destination and the file is moved from there.
	dir, err := os.MkdirTemp(filepath.Dir(dest), ".kubetective-report-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	tmp, err := record.NewStore(dir).Save(inc)
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// verdictOf is the kind of the top cause. The text of a cause can hold names.
func verdictOf(res *api.InvestigationResult) string {
	if h := topHypothesis(res); h != nil {
		return string(h.Category)
	}
	return "no cause found"
}

// issueLink fills in the issue. It only holds kinds, scores, the version and
// what the user typed.
func issueLink(res *api.InvestigationResult, cause string) string {
	var said strings.Builder
	shown := 0
	for _, h := range res.Hypotheses {
		if h.Score == nil || h.Status == model.StatusRuledOut || shown == 3 {
			continue
		}
		shown++
		fmt.Fprintf(&said, "- %s, %.0f%%\n", h.Category, h.Score.Score*100)
	}
	if shown == 0 {
		said.WriteString("- no cause found\n")
	}
	if cause = strings.TrimSpace(cause); cause == "" {
		cause = "(please describe it)"
	}
	body := fmt.Sprintf("**KubeTective %s said**\n\n%s\n**What really happened**\n\n%s\n\n**Recording**\n\n(attach kubetective-report.jsonl.txt here, after you have read it)\n",
		engine.Version, said.String(), cause)
	q := url.Values{"title": {"Wrong answer: " + verdictOf(res)}, "body": {body}}
	return newIssueURL + "?" + q.Encode()
}

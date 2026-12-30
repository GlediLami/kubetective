package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/GlediLami/kubetective/internal/llm"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

const formatHelp = "output format: text | json | markdown"

// checkFormat rejects a typo before the cluster is asked anything.
func checkFormat(format string) error {
	switch format {
	case "text", "json", "markdown":
		return nil
	}
	return fmt.Errorf("unknown format %q (want text, json or markdown)", format)
}

const detailsHelp = "text output with everything: all evidence with its points, timeline, changes, relationships and gaps"

func render(w io.Writer, format string, details bool, res *api.InvestigationResult) error {
	switch format {
	case "json":
		return renderJSON(w, res)
	case "markdown":
		return report.Markdown(w, res)
	}
	return renderReport(w, details, res, nil)
}

// renderReport writes the short text report, or the long one.
func renderReport(w io.Writer, details bool, res *api.InvestigationResult, explanation *llm.Explanation) error {
	if details {
		return renderText(w, res, explanation)
	}
	return renderShort(w, res, explanation)
}

// Exit codes of --exit-code. 1 stays what it is without the flag: wrong usage.
const (
	exitVerdict = 2 // the verdict is at or above the threshold
	exitFailed  = 3 // no verdict: the investigation itself failed
)

// exitError carries a process exit code out of a command.
type exitError struct {
	code int
	err  error // nil when the report already says everything
}

func (e *exitError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return fmt.Sprintf("exit status %d", e.code)
}

func (e *exitError) Unwrap() error { return e.err }

var severityOrder = []model.Severity{model.SevInfo, model.SevWarning, model.SevHigh, model.SevCritical}

func severityRank(s model.Severity) int {
	for i, v := range severityOrder {
		if v == s {
			return i
		}
	}
	return -1
}

// exitGate implements --exit-code for the commands that reach a verdict.
type exitGate struct{ threshold string }

func (g *exitGate) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&g.threshold, "exit-code", "", "exit 2 when the verdict has at least this severity (warning, high, critical), 3 when the investigation fails, 0 otherwise")
	cmd.Flags().Lookup("exit-code").NoOptDefVal = "high"
}

// wrap turns errors into exit code 3, so a script can tell "broken" from
// "could not look".
func (g *exitGate) wrap(run func(*cobra.Command, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if g.threshold == "" {
			return run(cmd, args)
		}
		if severityRank(g.severity()) < 1 {
			return fmt.Errorf("invalid --exit-code %q (want warning, high or critical)", g.threshold)
		}
		err := run(cmd, args)
		if _, ok := err.(*exitError); ok || err == nil {
			return err
		}
		return &exitError{code: exitFailed, err: err}
	}
}

func (g *exitGate) severity() model.Severity {
	s := strings.ToUpper(g.threshold)
	if s == "MEDIUM" {
		s = string(model.SevWarning)
	}
	return model.Severity(s)
}

// finishAll is finish for several verdicts. The worst one counts.
func (g *exitGate) finishAll(renderErr error, all []*api.InvestigationResult, missing int) error {
	var failed error
	if g.threshold != "" && missing > 0 {
		failed = &exitError{code: exitFailed, err: fmt.Errorf("%d target(s) were not investigated", missing)}
	}
	for _, res := range all {
		err := g.finish(renderErr, res)
		var e *exitError
		if err != nil && (!errors.As(err, &e) || e.code == exitVerdict) {
			return err
		}
		if err != nil {
			failed = err
		}
	}
	return failed
}

// finish compares the verdict with the threshold after it was printed.
func (g *exitGate) finish(renderErr error, res *api.InvestigationResult) error {
	if renderErr != nil || g.threshold == "" || res.Incident == nil {
		return renderErr
	}
	if text := report.NotFound(res); text != "" {
		return &exitError{code: exitFailed, err: errors.New(text)}
	}
	if res.Incident.Status == model.StatusNoData {
		return &exitError{code: exitFailed, err: errors.New("the target could not be read, see the evidence gaps")}
	}
	if severityRank(res.Incident.Severity) >= severityRank(g.severity()) {
		return &exitError{code: exitVerdict}
	}
	return nil
}

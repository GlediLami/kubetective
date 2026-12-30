package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/GlediLami/kubetective/internal/report"
)

// Every command writes through textOut and textErr. Names, messages and errors can
// hold what a cluster or a record says, and a terminal acts on some characters
// instead of showing them.
func textOut(cmd *cobra.Command) io.Writer { return visible{cmd.OutOrStdout()} }
func textErr(cmd *cobra.Command) io.Writer { return visible{cmd.ErrOrStderr()} }

// visible keeps those characters from a terminal, see report.Visible.
type visible struct{ to io.Writer }

func (v visible) Write(p []byte) (int, error) {
	if _, err := io.WriteString(v.to, report.Visible(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// raw is for JSON. A program reads it, and it escapes control characters itself.
func raw(w io.Writer) io.Writer {
	if v, ok := w.(visible); ok {
		return v.to
	}
	return w
}

func printError(w io.Writer, err error) { fmt.Fprintln(visible{w}, "error:", err) }

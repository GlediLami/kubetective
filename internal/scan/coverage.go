package scan

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// NotCovered are the areas that no scan looks at. Take one off the list when the
// scan learns it. The text output, the JSON and the web console all read it here.
var NotCovered = []string{"Flux", "Argo CD", "Helm releases", "volume usage", "storage systems", "TLS Secrets without cert-manager"}

// narrowedTo is the notice of a scan that wanted every namespace and got one.
func narrowedTo(ns string) string {
	return fmt.Sprintf("only namespace %s was scanned, because this account may not list pods in all namespaces. Problems elsewhere are not visible", ns)
}

// notCoveredGroups are the API groups behind NotCovered.
var notCoveredGroups = []string{"argoproj.io", "toolkit.fluxcd.io"}

// uncheck notes what could not be read. What no scan looks at is on the other
// list already.
func (r *Result) uncheck(kinds ...string) {
	for _, k := range kinds {
		if slices.ContainsFunc(notCoveredGroups, func(g string) bool { return strings.Contains(k, g) }) {
			continue
		}
		if !slices.Contains(r.Unchecked, k) {
			r.Unchecked = append(r.Unchecked, k)
		}
	}
}

// head comes first, so that nobody reads the counts as those of the cluster.
func (r *Result) head(w io.Writer, format string) {
	if r.Notice != "" {
		fmt.Fprintf(w, format, r.Notice)
	}
}

// mdNotes puts each note in a paragraph of its own.
func (r *Result) mdNotes(w io.Writer) {
	var b strings.Builder
	r.notes(&b)
	fmt.Fprint(w, strings.ReplaceAll(strings.TrimSpace(b.String()), "\n", "\n\n"), "\n")
}

// notes says what the scan could not see. Silence would read as good health.
func (r *Result) notes(w io.Writer) {
	if len(r.Unchecked) > 0 {
		fmt.Fprintf(w, "not checked, because they could not be read: %s\n", strings.Join(r.Unchecked, ", "))
	}
	if len(r.NotCovered) > 0 {
		fmt.Fprintf(w, "a scan never checks: %s\n", strings.Join(r.NotCovered, ", "))
	}
}

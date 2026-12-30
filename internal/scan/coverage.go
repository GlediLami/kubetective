package scan

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// NotCovered are the areas that no scan looks at. Take one off the list when the
// scan learns it. The text output, the JSON and the web console all read it here.
//
// The state of a Helm release is in a Secret, and KubeTective reads no Secrets.
var NotCovered = []string{"Helm releases without Flux or Argo CD", "volume usage", "storage systems", "TLS Secrets without cert-manager"}

// narrowedTo is the notice of a scan that wanted every namespace and got one.
func narrowedTo(ns string) string {
	return fmt.Sprintf("only namespace %s was scanned, because this account may not list pods in all namespaces. Problems elsewhere are not visible", ns)
}

// uncheck notes what could not be read, each kind once. A whole kind stands for
// the same kind in one namespace, which an investigation can add.
func (r *Result) uncheck(kinds ...string) {
	for _, k := range kinds {
		if slices.Contains(r.NotCovered, "Flux") && (strings.Contains(k, "toolkit.fluxcd.io") || strings.Contains(k, "argoproj.io")) {
			continue // on the other list already
		}
		whole, _, _ := strings.Cut(k, " in ")
		if !slices.Contains(r.Unchecked, k) && !slices.Contains(r.Unchecked, whole) {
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
	for _, n := range r.Notes {
		fmt.Fprintln(w, n)
	}
	if c := r.CustomResources; c != nil {
		if n := len(c.NotAllowed); n > 0 {
			fmt.Fprintf(w, "this account may not read %d kind(s) of custom resources, such as %s (see deploy/rbac-custom-resources.yaml)\n", n, strings.Join(c.NotAllowed[:min(n, 3)], ", "))
		}
		if len(c.Limits) > 0 {
			fmt.Fprintf(w, "not all custom resources were read: %s\n", strings.Join(c.Limits, ", "))
		}
	}
	if len(r.Unchecked) > 0 {
		fmt.Fprintf(w, "not checked, because they could not be read: %s\n", strings.Join(r.Unchecked, ", "))
	}
	if len(r.NotCovered) > 0 {
		fmt.Fprintf(w, "a scan never checks: %s\n", strings.Join(r.NotCovered, ", "))
	}
}

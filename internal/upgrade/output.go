package upgrade

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// maxNames bounds the names in one line. The JSON has all of them.
const maxNames = 5

// noteHeads is the line for several notes of one kind. Notes are many, and a
// reader needs the first two levels.
var noteHeads = map[string]string{
	"single-replica":      "workload(s) with one pod that no budget holds are down while it moves",
	"no-budget":           "workload(s) with several pods and no budget can be down at once, because nothing waits until a moved pod is ready",
	"empty-dir":           "workload(s) lose the content of an emptyDir",
	"host-path-read":      "workload(s) read files of their node",
	"long-termination":    "workload(s) may take more than 10 minutes to end",
	"pod-finalizer":       "workload(s) have pods with a finalizer that a controller has to remove",
	"volumes-move":        "node(s) have volumes that detach and attach again, so pods start later",
	"node-cordoned":       "node(s) are cordoned already, so nothing can move to them",
	"no-other-node":       "workload(s) fit on another node only when a pod with a lower priority leaves it",
	"deprecated-api":      "deprecated API version(s) are still asked for",
	"deprecated-api-hint": "object(s) were last written in an API version that goes",
}

func some(l []string) string {
	if len(l) > maxNames {
		return fmt.Sprintf("%s and %d more", strings.Join(l[:maxNames], ", "), len(l)-maxNames)
	}
	return strings.Join(l, ", ")
}

func (r *Result) of(l Level) []Finding {
	return slices.DeleteFunc(slices.Clone(r.Findings), func(f Finding) bool { return f.Level != l })
}

// notes groups the notes by kind.
func (r *Result) notes() (out []string) {
	by := map[string][]Finding{}
	var kinds []string
	for _, f := range r.of(Note) {
		if by[f.Kind] == nil {
			kinds = append(kinds, f.Kind)
		}
		by[f.Kind] = append(by[f.Kind], f)
	}
	for _, k := range kinds {
		if head := noteHeads[k]; len(by[k]) > 1 && head != "" {
			var names []string
			for _, f := range by[k] {
				names = append(names, f.Target.String())
			}
			out = append(out, fmt.Sprintf("%d %s: %s", len(names), head, some(names)))
			continue
		}
		for _, f := range by[k] {
			out = append(out, f.Text)
		}
	}
	return out
}

func (r *Result) head() string {
	s := fmt.Sprintf("%s: %d node(s), and %d pod(s) that a drain moves", r.Target, len(r.Nodes), r.PodsMoved)
	if r.ServerVersion != "" {
		s += fmt.Sprintf(". Kubernetes %s, checked for an upgrade to %s", r.ServerVersion, r.ToVersion)
	}
	return s
}

// verdict never says that nothing is wrong when something that matters was not read.
func (r *Result) verdict() string {
	worst, say := Hurts, "nothing was found that stops a drain or hurts"
	switch {
	case r.Counts.Blocks > 0:
		return fmt.Sprintf("%d thing(s) will stop a drain, and %d more will hurt", r.Counts.Blocks, r.Counts.Hurts)
	case r.Counts.Hurts > 0:
		worst, say = Blocks, fmt.Sprintf("nothing was found that stops a drain, and %d thing(s) will hurt", r.Counts.Hurts)
	}
	if blind := r.Blind(worst); len(blind) > 0 {
		return say + ", but this answer is not complete. Not checked: " + strings.Join(blind, ", ")
	}
	return say
}

const assumes = "one node is drained at a time, and it is back before the next one"

func (g Gap) line() string { return fmt.Sprintf("%s (%s): %s", g.Resource, g.Reason, g.Missing) }

// Text writes the answer for a terminal.
func (r *Result) Text(w io.Writer) {
	fmt.Fprintf(w, "%s\n%s\n", r.head(), r.verdict())
	i := 0
	for _, l := range []struct {
		level Level
		head  string
	}{{Blocks, "BLOCKS: the drain waits until somebody acts"}, {Hurts, "HURTS: the drain goes on, and something is lost, down or refused"}} {
		list := r.of(l.level)
		if len(list) > 0 {
			fmt.Fprintf(w, "\n%s\n", l.head)
		}
		for _, f := range list {
			i++
			fmt.Fprintf(w, "\n%2d. %s  [%s]\n    %s.\n", i, f.Target, f.Kind, f.Text)
			if len(f.Nodes) > 0 && f.Target.Kind != "node" {
				fmt.Fprintf(w, "    on: %s\n", some(f.Nodes))
			}
			fmt.Fprintf(w, "    who acts: %s\n    next: %s\n", f.Who.Label(), f.Next)
			if f.Check != "" {
				fmt.Fprintf(w, "    check: %s\n", f.Check)
			}
		}
	}
	if notes := r.notes(); len(notes) > 0 {
		fmt.Fprint(w, "\nNOTES\n")
		for _, n := range notes {
			fmt.Fprintf(w, "  - %s\n", n)
		}
	}
	if len(r.Unchecked) > 0 {
		fmt.Fprint(w, "\nNOT CHECKED\n")
		for _, g := range r.Unchecked {
			fmt.Fprintf(w, "  ! %s\n", g.line())
		}
	}
	fmt.Fprintf(w, "\nassumed: %s\nnever checked: %s\n", assumes, strings.Join(r.NotCovered, ", "))
}

// Markdown writes the answer for a ticket or a pull request.
func (r *Result) Markdown(w io.Writer, esc func(string) string) {
	fmt.Fprintf(w, "## Check before an upgrade\n\n%s.\n\n**%s**\n\n", esc(r.head()), esc(r.verdict()))
	if r.Counts.Blocks+r.Counts.Hurts > 0 {
		fmt.Fprint(w, "| Level | Object | What happens | Who acts | Next |\n|---|---|---|---|---|\n")
		for _, f := range r.Findings {
			if f.Level != Note {
				fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", f.Level, esc(f.Target.String()), esc(f.Text+"."), esc(f.Who.Label()), esc(f.Next))
			}
		}
		fmt.Fprintln(w)
	}
	for _, n := range r.notes() {
		fmt.Fprintf(w, "- note: %s\n", esc(n))
	}
	for _, g := range r.Unchecked {
		fmt.Fprintf(w, "- not checked: %s\n", esc(g.line()))
	}
	fmt.Fprintf(w, "\nAssumed: %s. Never checked: %s.\n", assumes, esc(strings.Join(r.NotCovered, ", ")))
}

// Brief is the answer for a reader that pays by the word, such as a model.
type Brief struct {
	*Result
	Notes []string `json:"notes"`
}

// Brief keeps what blocks or hurts, up to five names each, and one line for each
// kind of note.
func (r *Result) Brief() Brief {
	out := *r
	out.Findings = append(r.of(Blocks), r.of(Hurts)...)
	for i := range out.Findings {
		f := &out.Findings[i]
		f.Nodes, f.Pods = f.Nodes[:min(len(f.Nodes), maxNames)], f.Pods[:min(len(f.Pods), maxNames)]
	}
	return Brief{Result: &out, Notes: append([]string{}, r.notes()...)}
}

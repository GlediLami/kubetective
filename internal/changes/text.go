package changes

import (
	"fmt"
	"io"
	"strings"
	"time"
)

const stamp = "2006-01-02 15:04"

func (r *Result) heading() string {
	where := "in the cluster"
	if r.Namespace != "" {
		where = "in namespace " + r.Namespace
	}
	order := "newest first"
	if r.Around != nil {
		order = "oldest first"
	}
	return fmt.Sprintf("%d change(s) %s from %s to %s UTC, %s", r.Total, where, r.From.Format(stamp), r.To.Format(stamp), order)
}

// says is a change without its time and object.
func (c Change) says() string {
	s := c.Text
	if c.By != "" {
		s += " (by " + c.By + ")"
	}
	if c.Hint {
		s = "hint: " + s
	}
	return s
}

const undatedHead = "changes that may belong here, but the time is not known:"

func (u Undated) says() string {
	s := u.Text + ". When is not known"
	if u.After != nil {
		s += ", only that it was after " + u.After.Format(stamp) + " UTC"
	}
	if u.Before != nil {
		s += " and not after " + u.Before.Format(stamp) + " UTC"
	}
	return s
}

// notes say what the list could not see.
func (r *Result) notes() []string {
	var out []string
	if r.Next != "" {
		out = append(out, fmt.Sprintf("%d more. Next page: --page %s", r.Total-r.Offset-len(r.Changes), r.Next))
	}
	if r.Namespace != "" {
		out = append(out, "nodes, webhooks and custom resource definitions belong to the whole cluster and are not in this list")
	}
	if len(r.Unchecked) > 0 {
		out = append(out, "not checked, because they could not be read: "+strings.Join(r.Unchecked, ", "))
	}
	if len(r.Limits) > 0 {
		out = append(out, "not complete: "+strings.Join(r.Limits, ", "))
	}
	return out
}

// warning stands above the list. A reader who stops there must not think that
// nothing happened.
func (r *Result) warning() string {
	switch {
	case len(r.Unchecked) > 0 || len(r.Limits) > 0:
		return "Not everything could be read, so changes can be missing. The end of the list says what."
	case r.Total == 0:
		return "That does not mean that nothing changed. The end of the list says what it cannot show."
	}
	return ""
}

const noVerdict = "This is a list and no verdict. A change before a failure is not always its cause."

// Text renders the list for a terminal.
func (r *Result) Text(w io.Writer) {
	if r.Notice != "" {
		fmt.Fprintf(w, "note: %s\n\n", r.Notice)
	}
	fmt.Fprintf(w, "%s\n%s\n", r.heading(), noVerdict)
	if s := r.warning(); s != "" {
		fmt.Fprintln(w, s)
	}
	fmt.Fprintln(w)
	marked := r.Around == nil
	mark := func() {
		if !marked {
			fmt.Fprintf(w, "%s  ---- the time you asked for ----\n", r.Around.Format("01-02 15:04"))
			marked = true
		}
	}
	for _, c := range r.Changes {
		if r.Around != nil && c.At.After(*r.Around) {
			mark()
		}
		fmt.Fprintf(w, "%s  %s\n             %s\n", c.At.Format("01-02 15:04"), c.Object, c.says())
	}
	if r.Next == "" {
		mark()
	}
	fmt.Fprintln(w)
	if len(r.Undated) > 0 {
		fmt.Fprintln(w, undatedHead)
		for _, u := range r.Undated {
			fmt.Fprintf(w, "  - %s\n    %s\n", u.Object, u.says())
		}
		fmt.Fprintln(w)
	}
	for _, n := range r.notes() {
		fmt.Fprintln(w, n)
	}
	fmt.Fprintln(w, "what this list cannot show:")
	for _, n := range r.NotVisible {
		fmt.Fprintln(w, "  - "+n)
	}
}

// Markdown renders the list as a table. esc makes cluster text safe.
func (r *Result) Markdown(w io.Writer, esc func(string) string) {
	if r.Notice != "" {
		fmt.Fprintf(w, "> %s\n\n", esc(r.Notice))
	}
	fmt.Fprintf(w, "## %s\n\n%s\n\n", r.heading(), noVerdict)
	if s := r.warning(); s != "" {
		fmt.Fprintf(w, "%s\n\n", s)
	}
	if len(r.Changes) > 0 {
		fmt.Fprint(w, "| Time (UTC) | Object | Change | Seen in |\n|---|---|---|---|\n")
	}
	for _, c := range r.Changes {
		fmt.Fprintf(w, "| %s | %s | %s | %s |\n", c.At.Format(time.DateTime), esc(c.Object), esc(c.says()), c.Source)
	}
	fmt.Fprintln(w)
	if len(r.Undated) > 0 {
		fmt.Fprintf(w, "C%s\n\n", undatedHead[1:])
		for _, u := range r.Undated {
			fmt.Fprintf(w, "- %s: %s\n", esc(u.Object), esc(u.says()))
		}
		fmt.Fprintln(w)
	}
	for _, n := range r.notes() {
		fmt.Fprintf(w, "%s\n\n", esc(n))
	}
	fmt.Fprintln(w, "What this list cannot show:")
	fmt.Fprintln(w)
	for _, n := range r.NotVisible {
		fmt.Fprintf(w, "- %s\n", n)
	}
}

package scan

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

// maxRestarted bounds the workloads that are only worth a line. Each one costs an
// investigation.
const maxRestarted = 5

var backStatus = map[analyze.Comeback]string{analyze.Settled: "RESTARTED", analyze.Recovering: "RECOVERED", analyze.Recurring: "RECURRING"}

// These keys tell a restart apart from a failure of the same workload in the state
// file. A crash loop that comes after one restart is new.
const (
	restartedKey = "#restarted"
	recurringKey = "#recurring"
)

// backItem is a workload whose pods are ready again. A pod that its node took down
// goes to the line of the node, and nothing is left when all did.
func backItem(g Item, pods []*back, nodes map[string]*nodeRestart) (Item, bool) {
	var worst *back
	for _, b := range pods {
		if n := nodes[b.node]; n.explains(b) {
			if !slices.Contains(n.took, g.Target.String()) {
				n.took = append(n.took, g.Target.String())
			}
			continue
		}
		if worst == nil || b.State > worst.State {
			worst = b
		}
	}
	if worst == nil {
		return Item{}, false
	}
	it := Item{Type: TypeWorkload, Target: g.Target, PodsTotal: g.PodsTotal, pod: worst.Pod, back: worst}
	it.Symptom, it.key = fmt.Sprintf("restarted %d times: %s", worst.Count, worst.why()), g.Target.String()+restartedKey
	if worst.Count == 1 {
		it.Symptom = "restarted once: " + worst.why()
	}
	if worst.State == analyze.Recurring {
		it.key = g.Target.String() + recurringKey
	}
	return it, true
}

// again reports a workload that is worth a warning although it is ready.
func (it Item) again() bool { return it.back != nil && it.back.CanComeBack() }

// recurring reports one that nobody may see fail, because it is up most of the time.
func (it Item) recurring() bool { return it.back != nil && it.back.State == analyze.Recurring }

// addRestarted takes the workloads that nothing else reports.
func (r *Result) addRestarted(list, broken []Item, opt Options) {
	list = slices.DeleteFunc(list, func(it Item) bool {
		return slices.ContainsFunc(broken, func(b Item) bool { return b.Target == it.Target })
	})
	if opt.State != nil {
		for _, it := range list {
			// A crash loop is up between two crashes. It is not new after that.
			opt.State.keep(opt.Now, it.Target.String(), it.Target.String()+recurringKey)
		}
		for _, it := range broken {
			opt.State.keep(opt.Now, it.Target.String()+recurringKey)
		}
		list, r.KnownRestarted = opt.State.fresh(list, opt.Now)
	}
	r.RestartedSkipped = max(0, len(list)-maxRestarted)
	r.Restarted = list[:len(list)-r.RestartedSkipped]
	if opt.State != nil {
		opt.State.report(r.Restarted, opt.Now)
	}
}

// inPast words an item that is over: when it was, how it ended, and the cause if
// the investigation knows one.
func (it *Item) inPast(res *api.InvestigationResult) {
	if res != nil && it.Confidence > 0 && len(analyze.PastRestarts(res.Observations)) > 0 && !analyze.OnlyPast(score.Top(res.Hypotheses), res.Evidence, res.Observations) {
		// The container is fine, and what made it crash can still be there.
		it.Severity, it.key = model.SevWarning, ""
		note, _ := analyze.RestartNote(res.Observations, false)
		s := ". " + note
		it.Cause, it.noLog = it.Cause+s, it.noLog+s
		return
	}
	it.Severity, it.Status = model.SevInfo, backStatus[it.back.State]
	if it.again() {
		it.Severity = model.SevWarning
	}
	if !it.recurring() {
		it.Who, it.Next, it.nextNoLog = nil, "", "" // it is fine again, so nobody has to act
	}
	restart := "that restart"
	if it.back.Count > 1 {
		restart = "these restarts"
	}
	text := func(log bool, cause string) string {
		s := it.back.Text(false)
		if res != nil {
			if note, _ := analyze.RestartNote(res.Observations, log && it.Confidence == 0); note != "" {
				s = note
			}
		}
		if it.Confidence > 0 {
			s += ". What the evidence says about " + restart + ": " + cause
		}
		return s
	}
	it.Cause, it.noLog = text(true, it.Cause), text(false, it.noLog)
}

// moveBroken makes items of the restarted workloads whose cause is still there, and
// returns them.
func (r *Result) moveBroken() (moved []Item) {
	still := func(it Item) bool { return it.key == "" }
	for _, it := range r.Restarted {
		if still(it) {
			moved = append(moved, it)
		}
	}
	r.Items = append(r.Items, moved...)
	r.Restarted = slices.DeleteFunc(r.Restarted, still)
	return moved
}

func (r *Result) restarted(w io.Writer) {
	if len(r.Restarted) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s:\n", r.restartedHead())
	for _, it := range r.Restarted {
		mark := ""
		if it.again() {
			mark = "[" + strings.ToLower(string(it.Severity)) + "] "
		}
		fmt.Fprintf(w, "\n  %s%s\n    %s\n", mark, it.Target, it.line())
		if s := it.who(); s != "" {
			fmt.Fprintf(w, "    who acts: %s\n", s)
		}
		if it.Next != "" {
			fmt.Fprintf(w, "    next: %s\n", oneLine(it.Next))
		}
		fmt.Fprintf(w, "    details: %s\n", it.command())
	}
	if len(r.Risks)+r.KnownRisks == 0 {
		fmt.Fprintln(w)
	}
}

// canFailAgain counts the workloads that are ready now and may not stay so.
func (r *Result) canFailAgain() (n int) {
	for _, it := range r.Restarted {
		if it.again() {
			n++
		}
	}
	return n
}

func (r *Result) restartedHead() string {
	s := fmt.Sprintf("restarted, and not broken now: %d workload(s)", len(r.Restarted)+r.RestartedSkipped)
	if r.RestartedSkipped > 0 {
		s += fmt.Sprintf(", the first %d are shown", len(r.Restarted))
	}
	return s
}

func (r *Result) mdRestarted(w io.Writer, esc func(string) string) {
	if len(r.Restarted) == 0 {
		return
	}
	s := r.restartedHead()
	fmt.Fprintf(w, "### %s\n\n| Workload | What happened |\n|---|---|\n", strings.ToUpper(s[:1])+s[1:])
	for _, it := range r.Restarted {
		fmt.Fprintf(w, "| %s | %s |\n", esc(it.Target.String()), esc(it.line()))
	}
	fmt.Fprintln(w)
}

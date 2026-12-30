package scan

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

// maxRestarted bounds the workloads that are only worth a line. Each one costs an
// investigation.
const maxRestarted = 5

// restartedOnce starts the symptom of a pod whose container crashed once and is
// ready since then.
const restartedOnce = "restarted once: "

const statusRestarted = "RESTARTED"

// settled reports a container that crashed once, and is ready for longer than a
// start may take. With a second restart it is a crash loop.
func settled(s corev1.ContainerStatus, now time.Time) bool {
	return s.RestartCount == 1 && s.Ready && s.State.Running != nil && now.Sub(s.State.Running.StartedAt.Time) >= analyze.StartupGrace*time.Second
}

// restartedKey tells a restart apart from a failure of the same workload in the
// state file. A crash loop that comes later is new.
func restartedKey(it Item) string { return it.Target.String() + "#restarted" }

// addRestarted takes the workloads that nothing else reports.
func (r *Result) addRestarted(list, broken []Item, opt Options) {
	list = slices.DeleteFunc(list, func(it Item) bool {
		return slices.ContainsFunc(broken, func(b Item) bool { return b.Target == it.Target })
	})
	if opt.State != nil {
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
	if res != nil && it.Confidence > 0 && len(analyze.RestartedOnce(res.Observations)) > 0 && !analyze.OnlyPast(score.Top(res.Hypotheses), res.Evidence, res.Observations) {
		// The container is fine, and what made it crash can still be there.
		it.Severity, it.key = model.SevWarning, ""
		s := ". " + analyze.RestartNote(res.Observations, false)
		it.Cause, it.noLog = it.Cause+s, it.noLog+s
		return
	}
	it.Severity, it.Status, it.Who = model.SevInfo, statusRestarted, nil
	text := func(log bool, cause string) string {
		s := "It restarted once (" + strings.TrimPrefix(it.Symptom, restartedOnce) + ") and is ready since then"
		if res != nil {
			if note := analyze.RestartNote(res.Observations, log && it.Confidence == 0); note != "" {
				s = note
			}
		}
		if it.Confidence > 0 {
			s += ". What the evidence says about that restart: " + cause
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
		fmt.Fprintf(w, "\n  %s\n    %s\n    details: %s\n", it.Target, it.line(), it.command())
	}
	if len(r.Risks)+r.KnownRisks == 0 {
		fmt.Fprintln(w)
	}
}

func (r *Result) restartedHead() string {
	s := fmt.Sprintf("restarted once, and not broken now: %d workload(s)", len(r.Restarted)+r.RestartedSkipped)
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

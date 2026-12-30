package scan

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/analyze/certificate"
	"github.com/GlediLami/kubetective/internal/analyze/failedupdate"
	"github.com/GlediLami/kubetective/internal/collect/gitops"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/model"
)

// What began a moment ago is no problem yet, because most of it passes. It is no
// proof of health either, and people scan right after a deploy. So a scan names it,
// and does not say that nothing is broken.

const (
	statusEarly  = "TOOEARLY"
	tooEarlyText = "too early to say"
	maxEarly     = 10 // in text and markdown
)

// early makes an item for something that nobody can judge yet. what says what is
// seen, and says since when.
func early(typ string, target model.ResourceRef, since time.Time, what string) Item {
	it := Item{Type: typ, Target: target, Status: statusEarly, Severity: model.SevInfo, Symptom: tooEarlyText, Cause: what, pod: target}
	it.noLog = it.Cause
	if !since.IsZero() {
		at := since.UTC()
		it.Since = &at
	}
	return it
}

// began is "began to fail 3 minutes ago, too early to say".
func began(verb string, since, now time.Time) string {
	if since.IsZero() {
		return verb + " a moment ago, " + tooEarlyText
	}
	return fmt.Sprintf("%s %s ago, %s", verb, analyze.Moments(now.Sub(since)), tooEarlyText)
}

// startingAt starts the symptom of a pod that is not up and did not have the time.
const startingAt = "starting: "

func earlyPod(target model.ResourceRef, p *corev1.Pod, reason string, now time.Time) Item {
	at := since(p)
	verb := "began to start"
	if s := p.Status.StartTime; s != nil && at.Sub(s.Time) > analyze.StartupGrace*time.Second {
		verb = "stopped being ready"
	}
	it := early(TypeWorkload, target, at, fmt.Sprintf("%s. Pod %s is %s", began(verb, at, now), p.Name, strings.TrimPrefix(reason, startingAt)))
	it.pod = model.ResourceRef{Kind: "pod", Namespace: p.Namespace, Name: p.Name}
	return it
}

func earlyUpdate(f gitops.Failing, now time.Time) Item {
	what := began("began to fail", f.Since, now) + ": " + failedupdate.Claim(f.Fact(now))
	if f.State == gitops.StateProgressing {
		what = began("began to go in", f.Since, now) + ": " + analyze.CleanLine(strings.Join(strings.Fields(f.Message), " "))
	}
	it := early(TypeUpdate, f.Ref, f.Since, what)
	for _, a := range f.Affects {
		it.Affects = append(it.Affects, a.String())
	}
	return it
}

// earlyBudget is about a budget that Kubernetes has not counted since it changed. Until
// then it allows no eviction, whatever its rule says.
func earlyBudget(w model.ResourceRef, d k8scollect.Drain, now time.Time) Item {
	what := "PodDisruptionBudget " + d.Budget + " was made or changed"
	if d.Ready {
		what = "A pod of PodDisruptionBudget " + d.Budget + " became ready"
	}
	return early(TypeWorkload, w, d.Young, fmt.Sprintf("%s. Kubernetes has not counted the pods of this budget yet, so nobody knows whether it holds up the drain of node %s",
		began(what, d.Young, now), d.Pod.Spec.NodeName))
}

// earlyCustom puts young objects with one reason in one line, like customItems.
func earlyCustom(faults []customFault, now time.Time) []Item {
	out := customItems(faults)
	for i := range out {
		it := &out[i]
		var at time.Time
		if it.Since != nil {
			at = *it.Since
		}
		verb := "began to fail"
		if startingRE.MatchString(it.Objects.Reason) {
			verb = "began to start"
		}
		it.Cause = began(verb, at, now) + ": " + it.Cause
		it.noLog, it.Status, it.Severity, it.Who, it.Next = it.Cause, statusEarly, model.SevInfo, nil, ""
	}
	return out
}

// earlyCertificate reports a certificate that cert-manager may still be at work on.
func earlyCertificate(o model.Observation, now time.Time) (Item, bool) {
	ago := func(key string) (time.Time, bool) {
		n, ok := analyze.PayloadInt64(o.Payload, key)
		return now.Add(-time.Duration(n) * time.Second), ok
	}
	_, issued := analyze.PayloadInt64(o.Payload, "seconds_left")
	_, notIssued := certificate.Broken(o)
	if !issued && !notIssued && o.Kind == "certificate.state" && o.Payload["ready"] == false {
		at, _ := ago("age_seconds")
		return early(TypeCustom, o.Resource, at, began("was created", at, now)+". cert-manager has not issued it yet"), true
	}
	renew, planned := analyze.PayloadInt64(o.Payload, "seconds_to_renewal")
	if _, late := certificate.Expiring(o); issued && planned && renew < 0 && !late {
		at := now.Add(time.Duration(renew) * time.Second)
		return early(TypeCustom, o.Resource, at, began("its renewal was due", at, now)+". The certificate still works"), true
	}
	return Item{}, false
}

// addEarly keeps what nothing else reports. It never touches the state file, so a
// scan with --state reports it as new when it is old enough.
func (r *Result) addEarly(list []Item, elsewhere ...[]Item) {
	seen := map[string]bool{}
	for _, items := range elsewhere {
		for _, it := range items {
			seen[it.Target.String()] = true
		}
	}
	for _, it := range list {
		if k := it.Target.String(); !seen[k] {
			seen[k] = true
			r.TooEarly = append(r.TooEarly, it)
		}
	}
	order := []string{TypeUpdate, TypeWorkload, TypeCustom}
	sort.SliceStable(r.TooEarly, func(i, j int) bool {
		a, b := r.TooEarly[i], r.TooEarly[j]
		if x, y := slices.Index(order, a.Type), slices.Index(order, b.Type); x != y {
			return x < y
		}
		return a.Target.String() < b.Target.String()
	})
}

// moveStarting takes out what an investigation found to be on its way up, and returns it.
func (r *Result) moveStarting() (young []Item) {
	r.Items = slices.DeleteFunc(r.Items, func(it Item) bool {
		if it.Status != analyze.StatusStarting {
			return false
		}
		e := early(it.Type, it.Target, time.Time{}, it.Cause)
		e.Since, e.pod = it.Since, it.pod
		young = append(young, e)
		return true
	})
	r.addEarly(young, r.Items, r.TooEarly)
	return young
}

// quiet is the first line of a scan without a problem.
func (r *Result) quiet() string {
	switch {
	case r.Known > 0:
		return fmt.Sprintf("nothing new (%d known problem(s), %d pods checked)", r.Known, r.PodsScanned)
	case len(r.TooEarly) > 0:
		return fmt.Sprintf("too early to say whether something is broken: %d thing(s) changed a moment ago (%d pods checked)", len(r.TooEarly), r.PodsScanned)
	case r.canFailAgain() > 0:
		return fmt.Sprintf("nothing fails right now, but %d workload(s) crashed more than once and can fail again (%d pods checked)", r.canFailAgain(), r.PodsScanned)
	}
	if r.badNodes > 0 {
		return fmt.Sprintf("no workload is broken, but %d node(s) have a problem (%d pods checked)", r.badNodes, r.PodsScanned)
	}
	return fmt.Sprintf("nothing is broken (%d pods checked)", r.PodsScanned)
}

func (r *Result) tooEarly(w io.Writer) {
	if len(r.TooEarly) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s, scan again in some minutes: %d\n", tooEarlyText, len(r.TooEarly))
	for i, it := range r.TooEarly {
		if i == maxEarly {
			fmt.Fprintf(w, "\n  %d more, see --format=json\n", len(r.TooEarly)-i)
			break
		}
		fmt.Fprintf(w, "\n  %s\n    %s\n", it.Target, it.line())
		if len(it.Affects) > 0 {
			fmt.Fprintf(w, "    holds back: %s\n", some(it.Affects, maxExamples))
		}
		fmt.Fprintf(w, "    details: %s\n", it.command())
	}
	if len(r.Restarted)+len(r.Risks)+r.KnownRisks == 0 {
		fmt.Fprintln(w)
	}
}

func (r *Result) mdTooEarly(w io.Writer, esc func(string) string) {
	if len(r.TooEarly) == 0 {
		return
	}
	fmt.Fprintf(w, "### Too early to say, scan again in some minutes: %d\n\n| Object | What is seen |\n|---|---|\n", len(r.TooEarly))
	for i, it := range r.TooEarly {
		if i == maxEarly {
			fmt.Fprintf(w, "\n%d more not shown.\n", len(r.TooEarly)-i)
			break
		}
		fmt.Fprintf(w, "| %s | %s |\n", esc(it.Target.String()), esc(it.line()))
	}
	fmt.Fprintln(w)
}

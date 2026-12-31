// Package probe implements the probe-failure analyzer: it activates on
// Unhealthy events (liveness/readiness probe failures) and builds the
// "probe failing" hypothesis - the most common cause of unnecessary restarts
// and traffic loss.
package probe

import (
	"context"
	"fmt"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	weightEvent   = score.WeightPrimary
	weightMessage = score.WeightCorroborating
	weightRestart = score.WeightContextual
	weightKill    = score.WeightStrong        // the kubelet says that the probe killed the container
	weightBudget  = score.WeightCorroborating // the application was still starting, without an error
	weightTimeout = score.WeightContextual
	weightRollout = score.WeightContextual    // the pod is of the version rolled out last
	weightOOM     = score.WeightCorroborating // contradiction: an OOMKill outranks a failing probe
	// contradiction: the probe reports a problem that is explained elsewhere,
	// by a starved CPU or a dead dependency. The probe did its job.
	weightExplained = score.WeightPrimary
	// contradiction: the process ended by itself, so the probe is a witness.
	weightExit = score.WeightCorroborating
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string   { return "probe" }
func (a *Analyzer) Name() string { return "Probe Failures" }

// StatusLabel: probe state describes readiness, not why the process failed.
func (a *Analyzer) StatusLabel() string { return "UNHEALTHY" }
func (a *Analyzer) Precedence() int     { return 2 }

func (a *Analyzer) Supports(o model.Observation) bool {
	if o.Kind != "event.recorded" {
		return false
	}
	reason, _ := o.Payload["reason"].(string)
	if reason == "Unhealthy" {
		return true
	}
	msg, _ := o.Payload["message"].(string)
	return reason == "ProbeError" || strings.Contains(strings.ToLower(msg), "probe failed")
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	type probeFailure struct {
		events   []model.Observation
		restarts int64
	}
	groups := map[string]*probeFailure{}
	var order []string
	for _, o := range in.Observations {
		if !a.Supports(o) {
			continue
		}
		key := o.Resource.String()
		if groups[key] == nil {
			groups[key] = &probeFailure{}
			order = append(order, key)
		}
		groups[key].events = append(groups[key].events, o)
	}
	// OOMKilled on the same resource argues against the probe explanation: a
	// container the kernel killed for memory would fail its probes on the way
	// down, so the probe failure is the symptom rather than the cause.
	oomOnResource := map[string]bool{}
	for _, o := range in.Observations {
		if o.Kind == "container.terminated" && o.Payload["reason"] == "OOMKilled" {
			oomOnResource[o.Resource.String()] = true
		}
	}
	starved := analyze.CPUStarved(in.Observations)
	dead := analyze.DeadDependencies(in.Observations)
	kills, killers := analyze.ProbeKills(in.Observations), analyze.LastProbeKills(in.Observations)
	blocked := analyze.BlockedDependencies(in.Observations)
	alone := analyze.ExitedAlone(in.Observations)
	calls := analyze.UnansweredProbeCalls(in.Observations)
	ports := analyze.WrongPorts(in.Observations)
	version := analyze.NewVersion(in.Observations)
	custom := analyze.WaitsForCustom(in.Observations)
	hostDNS := analyze.HostDNSes(in.Observations)
	unreached := analyze.UnreachedCalls(in.Observations)
	slowStart := analyze.SlowStarts(in.Observations)
	for _, o := range in.Observations {
		g := groups[o.Resource.String()]
		if g == nil {
			continue
		}
		if n, ok := analyze.PayloadInt64(o.Payload, "restarts"); ok && o.Kind == "container.running" {
			g.restarts = n
		}
	}

	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence

	for _, key := range order {
		g := groups[key]
		res := g.events[len(g.events)-1].Resource
		last := g.events[len(g.events)-1]
		seen := len(g.events)
		killer, killed := killers[key]
		if killed {
			last, seen = killer.Message, killer.Failures
		}
		msg, _ := last.Payload["message"].(string)
		about := msg
		if killed && last.ID == "" {
			last = g.events[len(g.events)-1]
			about = fmt.Sprintf("the %s probe fails. Its message was not seen", killer.Probe)
		}

		findings = append(findings, model.Finding{
			ID:          fmt.Sprintf("probe.%s", res.Name),
			Analyzer:    a.ID(),
			Severity:    model.SevHigh,
			Title:       "Probe failing",
			Description: about,
			Timestamp:   last.Timestamp,
		})

		var terms []score.EvidenceTerm
		var evs []model.Evidence

		if seen > 0 {
			eEvent := model.Evidence{
				ID:     fmt.Sprintf("probe.%s.event", res.Name),
				Claim:  "kubelet reports unhealthy container",
				Weight: weightEvent, Strength: 1.0,
			}
			cite(&eEvent, killer.Message)
			evs = append(evs, eEvent)
			terms = append(terms, score.EvidenceTerm{ID: eEvent.ID, Label: fmt.Sprintf("Unhealthy event ×%d", seen), Weight: weightEvent, Strength: 1.0, Polarity: +1})
		}

		if says(msg) {
			eMsg := model.Evidence{
				ID:     fmt.Sprintf("probe.%s.message", res.Name),
				Claim:  "probe failure message",
				Weight: weightMessage, Strength: 1.0,
			}
			cite(&eMsg, killer.Message)
			evs = append(evs, eMsg)
			terms = append(terms, score.EvidenceTerm{ID: eMsg.ID, Label: fmt.Sprintf("probe: %s", analyze.ShortMessage(msg, 120)), Weight: weightMessage, Strength: 1.0, Polarity: +1})
		}
		if g.restarts > 0 {
			eRestart := model.Evidence{
				ID:     fmt.Sprintf("probe.%s.restart", res.Name),
				Claim:  "restarts follow probe failures",
				Weight: weightRestart, Strength: 1.0,
			}
			evs = append(evs, eRestart)
			terms = append(terms, score.EvidenceTerm{ID: eRestart.ID, Label: fmt.Sprintf("restarted after probe failures (×%d)", g.restarts), Weight: weightRestart, Strength: 1.0, Polarity: +1})
		}
		claim, noLog := fmt.Sprintf("Probe failing: %s", about), ""
		// A probe that fails because of something else is only the messenger, and so
		// is its kill.
		_, slow := starved[key]
		if n := kills[key]; n > 0 && !slow && len(dead[key]) == 0 && len(blocked[key]) == 0 {
			claim = fmt.Sprintf("The kubelet keeps killing the container because its probe fails: %s", msg)
			weight, why := weightKill, "because of it"
			if seen == 0 { // then the kill is all there is, and the kubelet says why
				claim = fmt.Sprintf("The kubelet keeps killing the container because its %s probe fails. The message of that probe was not seen", killer.Probe)
				weight, why = weightKill+weightEvent, "because of its "+killer.Probe+" probe"
			}
			eKill := model.Evidence{ID: fmt.Sprintf("probe.%s.kill", res.Name), Claim: "the kubelet killed the container because of the probe", Weight: weight, Strength: 1.0}
			evs = append(evs, eKill)
			terms = append(terms, score.EvidenceTerm{ID: eKill.ID, Label: fmt.Sprintf("the kubelet killed the container %s (×%d)", why, n), Weight: weight, Strength: 1.0, Polarity: +1})
			if killer.Timeout > 0 && analyze.TimedOut(msg) {
				claim += fmt.Sprintf(". The probe allows %d s for an answer", killer.Timeout)
				e := model.Evidence{ID: fmt.Sprintf("probe.%s.timeout", res.Name), Claim: "the probe has a timeout", Weight: weightTimeout, Strength: 1.0}
				evs = append(evs, e)
				terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: fmt.Sprintf("timeoutSeconds of the %s probe is %d", killer.Probe, killer.Timeout), Weight: weightTimeout, Strength: 1.0, Polarity: +1})
			}
		}
		if s, ok := slowStart[key]; ok && !slow && len(dead[key]) == 0 && len(blocked[key]) == 0 {
			noLog = slowClaim(s)
			claim = noLog + fmt.Sprintf(" (last log line: %q)", s.Line)
		}
		if s := slowStart[key]; s.Working && noLog != "" {
			e := model.Evidence{ID: fmt.Sprintf("probe.%s.budget", res.Name), Claim: "the application was still starting", Weight: weightBudget, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: fmt.Sprintf("the %s probe allows about %d s, and the log stops in the middle of its work", s.Probe, s.Budget), Weight: weightBudget, Strength: 1.0, Polarity: +1})
		} else if v, ok := version[key]; ok && v.Explains(msg, true) && !has(unreached, key) && !(killed && otherProbe(v)) {
			claim += v.Note()
			if noLog != "" {
				noLog += v.Note()
			}
			e := model.Evidence{ID: fmt.Sprintf("probe.%s.rollout", res.Name), Claim: "the pod came with the last rollout", Weight: weightRollout, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "this pod came with the last rollout, which changed " + analyze.Short(v.Text, 120), Weight: weightRollout, Strength: 1.0, Polarity: +1})
		}
		if oomOnResource[key] {
			eOOM := model.Evidence{
				ID:          fmt.Sprintf("probe.%s.oom", res.Name),
				Claim:       "OOMKilled observed - the probe failure is downstream of the kill",
				Contradicts: []string{},
				Weight:      weightOOM, Strength: 1.0,
			}
			evs = append(evs, eOOM)
			terms = append(terms, score.EvidenceTerm{ID: eOOM.ID, Label: "contradicting: OOMKilled present (probe failure is the symptom)", Weight: weightOOM, Strength: 1.0, Polarity: -1})
		}

		against := func(key, label string, weight float64) {
			e := model.Evidence{ID: fmt.Sprintf("probe.%s.%s", res.Name, key), Claim: label, Weight: weight, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "contradicting: " + label, Weight: weight, Strength: 1.0, Polarity: -1})
		}
		if s, ok := starved[key]; ok {
			against("cpu", fmt.Sprintf("CPU limit of %s explains the timeouts", s.Limit), weightExplained)
		}
		if d := dead[key]; len(d) > 0 {
			against("upstream", fmt.Sprintf("service %s, which this pod calls, is down", d[0].Service), weightExplained)
		}
		if w, ok := ports[key]; ok && len(dead[key]) == 0 {
			against("port", fmt.Sprintf("this pod calls port %s of service %s, which the service does not have", w.Port, w.Service), weightExplained)
		}
		if r, ok := custom[key]; ok {
			against("custom", fmt.Sprintf("this pod waits for %s, which is not ready", r.Name()), weightExplained)
		}
		if d, ok := hostDNS[key]; ok {
			against("hostdns", "the pod asks the DNS of its node, which does not know service "+d.Service, weightExplained)
		} else if has(unreached, key) && len(dead[key]) == 0 && len(blocked[key]) == 0 {
			against("unreached", "the log names a call that failed", weightExplained)
		}
		if code, ok := alone[key]; ok {
			against("exit", fmt.Sprintf("the process ended by itself (exit code %d), the kubelet did not kill it", code), weightExit)
		}
		if _, ok := calls[key]; ok {
			against("callsout", "the probe asks another address, and that one does not answer", weightExplained)
		}
		if b := blocked[key]; len(b) > 0 && (b[0].ViaKind == "probe" || kills[key] == 0) {
			against("netpolicy", fmt.Sprintf("a NetworkPolicy keeps this pod from service %s", b[0].Service), weightExplained)
		}

		h := model.Hypothesis{
			ID:         fmt.Sprintf("probe.%s", res.Name),
			Claim:      claim,
			ClaimNoLog: noLog,
			Category:   model.CatProbe,
			Status:     model.StatusLikely,
			Score:      breakdown(terms),
		}
		for _, e := range evs {
			h.Evidence = append(h.Evidence, e.ID)
		}
		hypotheses = append(hypotheses, h)
		evidence = append(evidence, evs...)
	}
	return findings, hypotheses, evidence, nil
}

// cite names the event that was read, because the rules in trace.go would take every
// Unhealthy event of the pod.
func cite(e *model.Evidence, o model.Observation) {
	if o.ID != "" {
		e.Observation, e.Facts = o.ID, []string{o.ID}
	}
}

// otherProbe reports a rollout that changed only the readiness probe, which kills nothing.
func otherProbe(v analyze.Rollout) bool {
	p, ok := v.OnlyProbes()
	return ok && p == "readiness"
}

// says reports a message with a reason in it. A command that prints nothing leaves only
// "Readiness probe failed: ".
func says(msg string) bool {
	_, why, ok := strings.Cut(msg, "probe failed:")
	return msg != "" && (!ok || strings.TrimSpace(why) != "")
}

func has(m map[string]analyze.Unreached, key string) bool {
	_, ok := m[key]
	return ok
}

func slowClaim(s analyze.SlowStart) string {
	switch {
	case s.Working:
		return fmt.Sprintf("The container needs longer to start than the %s probe allows: the kubelet kills it after about %d s, while it still starts", s.Probe, s.Budget)
	case s.Answers:
		return fmt.Sprintf("The %s probe gets the answer 503, and the kubelet kills the container after about %d s. Either the application needs longer to start, or it never becomes healthy", s.Probe, s.Budget)
	}
	return fmt.Sprintf("Nothing answers on the port of the %s probe, and the kubelet kills the container after about %d s. Either the application needs longer to start, or it never opens that port", s.Probe, s.Budget)
}

func breakdown(terms []score.EvidenceTerm) *model.ScoreBreakdown {
	bd := score.Breakdown(model.Hypothesis{}, terms, 0)
	return &bd
}

func (a *Analyzer) NeedsEvidence(_ model.Hypothesis) []analyze.EvidenceRequest { return nil }

func (a *Analyzer) Explain(f model.Finding) string {
	return fmt.Sprintf("%s: %s", f.Title, f.Description)
}

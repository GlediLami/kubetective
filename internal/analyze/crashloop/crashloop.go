// Package crashloop implements the CrashLoopBackOff analyzer: it activates on
// container.waiting with reason CrashLoopBackOff (or repeated non-zero exits)
// and builds the "application crash loop" hypothesis.
package crashloop

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/score"
)

const (
	weightWaiting  = score.WeightPrimary
	weightExitCode = score.WeightSupporting
	weightRestarts = score.WeightContextual
	weightRollout  = score.WeightContextual    // the pod is of the version rolled out last
	weightLogs     = score.WeightContextual    // container logs captured (adaptive collection)
	weightOOM      = score.WeightCorroborating // contradiction: OOMKilled is the more specific explanation
	weightFault    = score.WeightSupporting    // the log names a setting of the pod
	weightUpstream = score.WeightCorroborating // contradiction: the app exits because something it needs is down
)

type Analyzer struct{}

func New() *Analyzer { return &Analyzer{} }

func (a *Analyzer) ID() string   { return "crashloop" }
func (a *Analyzer) Name() string { return "CrashLoopBackOff" }

// StatusLabel: the loop itself, once no more specific cause is present.
func (a *Analyzer) StatusLabel() string { return "CRASHLOOPBACKOFF" }
func (a *Analyzer) Precedence() int     { return 4 }

func (a *Analyzer) Supports(o model.Observation) bool {
	if o.Kind == "container.waiting" {
		return o.Payload["reason"] == "CrashLoopBackOff"
	}
	if o.Kind == "container.terminated" {
		if r, ok := o.Payload["reason"].(string); ok {
			return r != "OOMKilled" && r != "Completed"
		}
	}
	return false
}

func (a *Analyzer) Analyze(_ context.Context, in *analyze.AnalysisInput) ([]model.Finding, []model.Hypothesis, []model.Evidence, error) {
	type crash struct {
		waiting   bool
		terminals []model.Observation
		restarts  int64
	}
	groups := map[string]*crash{}
	var order []string

	for _, o := range in.Observations {
		if o.Kind == "container.waiting" && o.Payload["reason"] == "CrashLoopBackOff" {
			key := o.Resource.String()
			if groups[key] == nil {
				groups[key] = &crash{}
				order = append(order, key)
			}
			groups[key].waiting = true
		}
	}
	// Between two back-offs the kubelet reports the container as terminated,
	// not waiting. A non-zero exit after at least two restarts is the same
	// loop seen at a different moment, so it opens a group too. Without this
	// the verdict depended on when the investigation happened to run.
	for _, o := range in.Observations {
		if o.Kind != "container.terminated" || !crashedRepeatedly(o) {
			continue
		}
		key := o.Resource.String()
		if groups[key] == nil {
			groups[key] = &crash{}
			order = append(order, key)
		}
	}
	for _, o := range in.Observations {
		g := groups[o.Resource.String()]
		if g == nil {
			continue
		}
		if o.Kind == "container.terminated" {
			g.terminals = append(g.terminals, o)
		}
		if n, ok := analyze.PayloadInt64(o.Payload, "restarts"); ok {
			g.restarts = n
		}
	}

	// OOMKilled presence → contradiction (memory exhaustion is more specific).
	oomOnResource := map[string]bool{}
	for _, o := range in.Observations {
		if o.Kind == "container.terminated" && o.Payload["reason"] == "OOMKilled" {
			oomOnResource[o.Resource.String()] = true
		}
	}
	dead := analyze.DeadDependencies(in.Observations)
	kills := analyze.ProbeKills(in.Observations)
	noDNS, hostDNS := analyze.DNSBlocked(in.Observations), analyze.HostDNSes(in.Observations)
	version := analyze.NewVersion(in.Observations)
	faults := analyze.SpecFaults(in.Observations)
	outside := analyze.KilledFromOutside(in.Observations)
	calls := analyze.UnreachedCalls(in.Observations)
	noNames := analyze.DNSState(in.Observations).Down
	ports := analyze.WrongPorts(in.Observations)
	blocked := analyze.BlockedDependencies(in.Observations)
	// Log snippets (adaptive collection): captured logs corroborate the crash
	// and are kept for human inspection.
	logLines := map[string]int{}
	errorLine := map[string]string{}
	lastLine := map[string]string{}
	for _, o := range in.Observations {
		if o.Kind == "log.snippet" {
			if n, ok := analyze.PayloadInt64(o.Payload, "line_count"); ok {
				logLines[o.Resource.String()] = int(n)
			}
			if l, ok := analyze.ErrorLine(o); ok {
				errorLine[o.Resource.String()] = l
			}
			lastLine[o.Resource.String()] = analyze.LastLine(o)
		}
	}

	var findings []model.Finding
	var hypotheses []model.Hypothesis
	var evidence []model.Evidence

	for _, key := range order {
		g := groups[key]
		res := findResource(in.Observations, key)
		if len(g.terminals) > 0 {
			res = g.terminals[0].Resource
		}
		var codes []int64
		for _, t := range g.terminals {
			if c, ok := analyze.PayloadInt64(t.Payload, "exit_code"); ok {
				codes = append(codes, c)
			}
		}
		if len(codes) == 0 {
			// While waiting in CrashLoopBackOff the exit code sits in the
			// container's last termination state.
			for _, o := range in.Observations {
				if o.Kind == "container.waiting" && o.Resource.String() == key {
					if c, ok := analyze.PayloadInt64(o.Payload, "last_exit_code"); ok {
						codes = append(codes, c)
					}
				}
			}
		}
		exitLabel := "exit code(s) unknown"
		if len(codes) > 0 {
			exitLabel = fmt.Sprintf("exit codes %v", codes)
		}

		findings = append(findings, model.Finding{
			ID:          fmt.Sprintf("crashloop.%s", res.Name),
			Analyzer:    a.ID(),
			Severity:    model.SevHigh,
			Title:       fmt.Sprintf("CrashLoopBackOff (restarts: %d)", g.restarts),
			Description: fmt.Sprintf("container keeps crashing and backing off; %s", exitLabel),
			Timestamp:   lastTs(g.terminals),
		})

		var terms []score.EvidenceTerm
		var evs []model.Evidence

		eWaiting := model.Evidence{
			ID:     fmt.Sprintf("crashloop.%s.waiting", res.Name),
			Claim:  "container stuck in CrashLoopBackOff",
			Weight: weightWaiting, Strength: 1.0,
		}
		evs = append(evs, eWaiting)
		waitingLabel := "CrashLoopBackOff state"
		if !g.waiting {
			waitingLabel = "crashed again after restart (between back-offs)"
		}
		terms = append(terms, score.EvidenceTerm{ID: eWaiting.ID, Label: waitingLabel, Weight: weightWaiting, Strength: 1.0, Polarity: +1})

		eExit := model.Evidence{
			ID:     fmt.Sprintf("crashloop.%s.exit", res.Name),
			Claim:  "repeated non-zero exit codes",
			Weight: weightExitCode, Strength: 1.0,
		}
		evs = append(evs, eExit)
		if len(codes) > 0 {
			terms = append(terms, score.EvidenceTerm{ID: eExit.ID, Label: fmt.Sprintf("non-zero exit codes: %v", codes), Weight: weightExitCode, Strength: 1.0, Polarity: +1})
		}

		eRestart := model.Evidence{
			ID:     fmt.Sprintf("crashloop.%s.restarts", res.Name),
			Claim:  "reproduced after restart",
			Weight: weightRestarts, Strength: 1.0,
		}
		evs = append(evs, eRestart)
		if g.restarts > 1 {
			terms = append(terms, score.EvidenceTerm{ID: eRestart.ID, Label: fmt.Sprintf("reproduced after restart (×%d)", g.restarts), Weight: weightRestarts, Strength: 1.0, Polarity: +1})
		}

		if oomOnResource[key] {
			eOOM := model.Evidence{
				ID:          fmt.Sprintf("crashloop.%s.oom", res.Name),
				Claim:       "OOMKilled observed - memory exhaustion is more specific",
				Contradicts: []string{},
				Weight:      weightOOM, Strength: 1.0,
			}
			evs = append(evs, eOOM)
			terms = append(terms, score.EvidenceTerm{ID: eOOM.ID, Label: "contradicting: OOMKilled present (more specific explanation)", Weight: weightOOM, Strength: 1.0, Polarity: -1})
		}
		if d := dead[key]; len(d) > 0 {
			eUp := model.Evidence{
				ID:     fmt.Sprintf("crashloop.%s.upstream", res.Name),
				Claim:  "a service this pod calls is down",
				Weight: weightUpstream, Strength: 1.0,
			}
			evs = append(evs, eUp)
			terms = append(terms, score.EvidenceTerm{ID: eUp.ID, Label: fmt.Sprintf("contradicting: service %s, which this pod calls, is down", d[0].Service), Weight: weightUpstream, Strength: 1.0, Polarity: -1})
		}
		if n := kills[key]; n > 0 {
			eKill := model.Evidence{
				ID:     fmt.Sprintf("crashloop.%s.probekill", res.Name),
				Claim:  "the kubelet killed the container because of a failed probe",
				Weight: weightUpstream, Strength: 1.0,
			}
			evs = append(evs, eKill)
			terms = append(terms, score.EvidenceTerm{ID: eKill.ID, Label: fmt.Sprintf("contradicting: the kubelet killed it after failed probes (×%d), it did not exit on its own", n), Weight: weightUpstream, Strength: 1.0, Polarity: -1})
		}
		if w, ok := ports[key]; ok && len(dead[key]) == 0 {
			ePort := model.Evidence{ID: fmt.Sprintf("crashloop.%s.port", res.Name), Claim: "this pod calls a port that the service does not have", Weight: weightUpstream, Strength: 1.0}
			evs = append(evs, ePort)
			terms = append(terms, score.EvidenceTerm{ID: ePort.ID, Label: fmt.Sprintf("contradicting: this pod calls port %s of service %s, which the service does not have", w.Port, w.Service), Weight: weightUpstream, Strength: 1.0, Polarity: -1})
		}
		if p := noDNS[key]; p != "" {
			eDNS := model.Evidence{ID: fmt.Sprintf("crashloop.%s.dnspolicy", res.Name), Claim: "a NetworkPolicy blocks DNS and a lookup failed", Weight: weightUpstream, Strength: 1.0}
			evs = append(evs, eDNS)
			terms = append(terms, score.EvidenceTerm{ID: eDNS.ID, Label: "contradicting: NetworkPolicy " + p + " keeps this pod from DNS, and a lookup failed", Weight: weightUpstream, Strength: 1.0, Polarity: -1})
		}
		if d, ok := hostDNS[key]; ok {
			e := model.Evidence{ID: fmt.Sprintf("crashloop.%s.hostdns", res.Name), Claim: "a lookup failed, and the pod asks the DNS of its node", Weight: weightUpstream, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "contradicting: the pod asks the DNS of its node, which does not know service " + d.Service, Weight: weightUpstream, Strength: 1.0, Polarity: -1})
		} else if u, ok := calls[key]; ok && u.Lookup && noNames {
			e := model.Evidence{ID: fmt.Sprintf("crashloop.%s.dnsdown", res.Name), Claim: "a lookup failed, and the cluster DNS is down", Weight: weightUpstream, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "contradicting: a lookup failed, and the cluster DNS has no ready pods", Weight: weightUpstream, Strength: 1.0, Polarity: -1})
		}
		if b := blocked[key]; len(b) > 0 {
			eNet := model.Evidence{
				ID:     fmt.Sprintf("crashloop.%s.netpolicy", res.Name),
				Claim:  "a NetworkPolicy blocks a service this pod calls",
				Weight: weightUpstream, Strength: 1.0,
			}
			evs = append(evs, eNet)
			terms = append(terms, score.EvidenceTerm{ID: eNet.ID, Label: fmt.Sprintf("contradicting: a NetworkPolicy keeps this pod from service %s", b[0].Service), Weight: weightUpstream, Strength: 1.0, Polarity: -1})
		}
		if n := logLines[key]; n > 0 {
			eLogs := model.Evidence{
				ID:     fmt.Sprintf("crashloop.%s.logs", res.Name),
				Claim:  "container logs captured",
				Weight: weightLogs, Strength: 1.0,
			}
			evs = append(evs, eLogs)
			label := fmt.Sprintf("container logs captured (%d lines)", n)
			if l := errorLine[key]; l != "" {
				label = fmt.Sprintf("log: %q", l)
			} else if l := lastLine[key]; l != "" {
				label = fmt.Sprintf("last log line: %q", l)
			}
			terms = append(terms, score.EvidenceTerm{ID: eLogs.ID, Label: label, Weight: weightLogs, Strength: 1.0, Polarity: +1, Log: errorLine[key]+lastLine[key] != ""})
		}

		claim := fmt.Sprintf("Application crash loop: container exits repeatedly (%s)", exitLabel)
		quote, note := "", ""
		// What the application said last is what a reader looks for. A process
		// that was killed did not say why.
		if l := errorLine[key]; l != "" && kills[key] == 0 && !oomOnResource[key] {
			quote = fmt.Sprintf(". Its log says: %q", l)
		} else if l := lastLine[key]; l != "" && kills[key] == 0 && !oomOnResource[key] {
			quote = fmt.Sprintf(". The last line of its log: %q", l)
		}
		// Addresses are taken out of log lines, and this one is what the reader needs.
		if u, ok := calls[key]; ok && quote != "" && u.Target != "" && !strings.Contains(quote, u.Host()) {
			quote += ". The call was to " + u.Target
		}
		fault, faulty := faults[key]
		faulty = faulty && kills[key] == 0 && !oomOnResource[key]
		if faulty {
			e := model.Evidence{ID: fmt.Sprintf("crashloop.%s.%s", res.Name, fault.Key), Claim: "the log names a setting of the pod", Weight: weightFault, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: fault.Label(), Weight: weightFault, Strength: 1.0, Polarity: +1})
			note = ". " + fault.Claim
		}
		// A change that has nothing to do with the reason would only lead away from it.
		if v, ok := version[key]; ok && v.Explains(errorLine[key], false) && !(faulty && fault.OfAFile()) {
			note += v.Note()
			eNew := model.Evidence{ID: fmt.Sprintf("crashloop.%s.rollout", res.Name), Claim: "the pod came with the last rollout", Weight: weightRollout, Strength: 1.0}
			evs = append(evs, eNew)
			terms = append(terms, score.EvidenceTerm{ID: eNew.ID, Label: "this pod came with the last rollout, which changed " + analyze.Short(v.Text, 120), Weight: weightRollout, Strength: 1.0, Polarity: +1})
		}

		if k, ok := outside[key]; ok {
			claim, note = k.Claim(), ""
			e := model.Evidence{ID: fmt.Sprintf("crashloop.%s.killed", res.Name), Claim: "SIGKILL, and Kubernetes did not send it", Weight: weightFault, Strength: 1.0}
			evs = append(evs, e)
			terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: "exit code 137 without OOMKilled, without a memory limit and without a failed probe", Weight: weightFault, Strength: 1.0, Polarity: +1})
			if k.Why != "" {
				e := model.Evidence{ID: fmt.Sprintf("crashloop.%s.killnode", res.Name), Claim: "the node says why", Weight: weightFault, Strength: 1.0}
				evs = append(evs, e)
				terms = append(terms, score.EvidenceTerm{ID: e.ID, Label: k.Says, Weight: weightFault, Strength: 1.0, Polarity: +1})
			} else if v, ok := version[key]; ok && v.Explains("", false) {
				note = v.Note()
			}
		}
		h := model.Hypothesis{
			ID:       fmt.Sprintf("crashloop.%s", res.Name),
			Claim:    claim + quote + note,
			Category: model.CatCrashLoop,
			Status:   model.StatusLikely,
			Score:    scoreBreakdown(terms),
		}
		if quote != "" {
			h.ClaimNoLog = claim + note
		}
		for _, e := range evs {
			h.Evidence = append(h.Evidence, e.ID)
		}
		if len(codes) == 0 && logLines[key] == 0 {
			// Exit cause unknown and no logs captured yet → the adaptive loop
			// will request them.
			h.Missing = append(h.Missing, fmt.Sprintf("crashloop.%s.exit-logs", res.Name))
		}
		hypotheses = append(hypotheses, h)
		evidence = append(evidence, evs...)
	}
	return findings, hypotheses, evidence, nil
}

// crashedRepeatedly reports a container that exited non-zero (not OOM) after
// at least two restarts.
func crashedRepeatedly(o model.Observation) bool {
	r, _ := o.Payload["reason"].(string)
	if r == "OOMKilled" || r == "Completed" {
		return false
	}
	code, ok := analyze.PayloadInt64(o.Payload, "exit_code")
	if !ok || code == 0 {
		return false
	}
	restarts, ok := analyze.PayloadInt64(o.Payload, "restarts")
	return ok && restarts >= 2
}

func scoreBreakdown(terms []score.EvidenceTerm) *model.ScoreBreakdown {
	bd := score.Breakdown(model.Hypothesis{}, terms, 0)
	return &bd
}

func findResource(obs []model.Observation, key string) model.ResourceRef {
	for _, o := range obs {
		if o.Resource.String() == key {
			return o.Resource
		}
	}
	return model.ResourceRef{Name: key}
}

func lastTs(ts []model.Observation) time.Time {
	var t time.Time
	for _, o := range ts {
		if o.Timestamp.After(t) {
			t = o.Timestamp
		}
	}
	return t
}

func (a *Analyzer) NeedsEvidence(h model.Hypothesis) []analyze.EvidenceRequest {
	// Exit cause unknown → container logs (tail) may reveal it; the adaptive
	// loop fetches them in a second collection round.
	var out []analyze.EvidenceRequest
	for _, m := range h.Missing {
		if strings.HasSuffix(m, ".exit-logs") {
			out = append(out, analyze.EvidenceRequest{
				HypothesisID: h.ID,
				Description:  "container logs to find the crash exit cause",
				Collector:    "kubernetes",
				QueryHint:    "logs",
				Cost:         2,
			})
		}
	}
	return out
}

func (a *Analyzer) Explain(f model.Finding) string {
	return fmt.Sprintf("%s: %s", f.Title, strings.ToLower(f.Description))
}

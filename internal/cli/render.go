package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/GlediLami/kubetective/internal/benchmark"
	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/diag"
	"github.com/GlediLami/kubetective/internal/llm"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/score"
	"github.com/GlediLami/kubetective/pkg/api"
)

// renderText renders the long report, for --details:
// header card → ALERT → ROOT CAUSE → EVIDENCE → TIMELINE → WHAT CHANGED →
// RELATIONSHIPS → GAPS → RECOMMENDATION → AI SYNTHESIS (optional).
// "Collect more than you show".
//
// Names, log lines and records can hold anything, so nothing reaches the
// terminal that it would act on.
func renderText(w io.Writer, res *api.InvestigationResult, explanation *llm.Explanation) error {
	var b strings.Builder
	if err := writeText(&b, res, explanation); err != nil {
		return err
	}
	_, err := io.WriteString(w, report.Visible(b.String()))
	return err
}

func writeText(w io.Writer, res *api.InvestigationResult, explanation *llm.Explanation) error {
	inc := res.Incident
	if text := report.NotFound(res); text != "" {
		if res.Alert != nil {
			fmt.Fprintln(w, report.Firing(res.Alert))
		}
		fmt.Fprintln(w, text)
		return nil
	}

	card := newCard(w)
	card.top()
	if inc != nil {
		card.row("INCIDENT", inc.Target.String())
		card.row("Status", inc.Status)
		card.row("Severity", string(inc.Severity))
		if inc.Confidence > 0 {
			card.row("Confidence", fmt.Sprintf("%.0f%%", inc.Confidence*100))
		}
	}
	card.bottom()

	if lines := report.AlertLines(res); len(lines) > 0 {
		fmt.Fprintln(w, "\nALERT")
		for _, l := range lines {
			fmt.Fprintf(w, "  %s\n", l)
		}
	}

	if top := topHypothesis(res); top != nil {
		fmt.Fprintln(w, "\nROOT CAUSE")
		fmt.Fprintf(w, "  %s\n", top.Claim)
		if who := res.Who; who != nil {
			fmt.Fprintln(w, "\nWHO ACTS")
			fmt.Fprintf(w, "  %s. %s\n", who.Label(), who.Reason)
			if text := who.OwnerText(); text != "" {
				fmt.Fprintf(w, "  owner: %s\n", text)
			}
			if list := report.NotVisible(res); len(list) > 0 {
				fmt.Fprintf(w, "  not visible: %s\n", strings.Join(list, ", "))
			}
		}
		fmt.Fprintln(w, "\nEVIDENCE")
		for _, line := range top.Score.Lines {
			mark := "✓"
			if line.Delta < 0 {
				mark = "✗"
			}
			fmt.Fprintf(w, "  %s %s (%+.0f)\n", mark, line.Label, line.Delta)
		}
		if top.Score.GapPenalty > 0 {
			fmt.Fprintf(w, "  ! missing-evidence penalty (%.0f)\n", -top.Score.GapPenalty)
		}
		if len(top.Missing) > 0 {
			fmt.Fprintf(w, "  ! missing expected evidence: %d item(s)\n", len(top.Missing))
		}
	} else if inc != nil && len(inc.Unexplained) > 0 {
		fmt.Fprintln(w, "\nROOT CAUSE")
		fmt.Fprintln(w, "  Unknown. Something is broken, and the evidence does not say why:")
		for _, u := range inc.Unexplained {
			fmt.Fprintf(w, "  - %s\n", u)
		}
	}

	if inc != nil && inc.Note != "" {
		fmt.Fprintln(w, "\nNOTE")
		fmt.Fprintf(w, "  %s\n", inc.Note)
	}

	if inc != nil && inc.Status == model.StatusNoData {
		fmt.Fprintln(w, "\nNO VERDICT")
		fmt.Fprintln(w, "  The target could not be read, so this says nothing about its health.")
	}

	if len(res.SeenBefore) > 0 {
		fmt.Fprintln(w, "\nSEEN BEFORE")
		for _, p := range res.SeenBefore {
			fmt.Fprintf(w, "  %s\n", report.Past(p))
		}
	}

	if len(res.Dependents) > 0 {
		fmt.Fprintln(w, "\nBLAST RADIUS")
		for _, d := range res.Dependents {
			fmt.Fprintf(w, "  %s\n", report.DependentLine(d))
		}
	}

	if len(res.Timeline) > 0 {
		fmt.Fprintln(w, "\nTIMELINE")
		shown := 0
		for _, ev := range res.Timeline {
			if shown >= 12 {
				fmt.Fprintf(w, "  … (%d more)\n", len(res.Timeline)-shown)
				break
			}
			shown++
			fmt.Fprintf(w, "  %s  (t%+dm)  %s %s\n",
				ev.Observation.Timestamp.Local().Format("15:04:05"),
				int(ev.Offset.Minutes()),
				ev.Observation.Kind,
				strings.TrimSpace(strings.SplitN(report.Reason(ev.Observation.Payload), "\n", 2)[0]),
			)
		}
	}

	if len(res.Changes) > 0 {
		fmt.Fprintln(w, "\nWHAT CHANGED")
		shown := 0
		for _, ch := range res.Changes {
			if shown >= 5 {
				break
			}
			shown++
			fmt.Fprintf(w, "  %d. %s - %s (relevance %.0f%%)\n",
				shown, ch.Resource.String(), ch.Description, ch.Relevance*100)
		}
	}

	if res.Graph != nil && len(res.Graph.Edges) > 0 {
		fmt.Fprintln(w, "\nRELATIONSHIPS")
		shown := 0
		for _, e := range res.Graph.Edges {
			if shown >= 8 {
				fmt.Fprintf(w, "  … (%d more)\n", len(res.Graph.Edges)-shown)
				break
			}
			shown++
			fmt.Fprintf(w, "  %s --%s--> %s\n", e.From.String(), e.Kind, e.To.String())
		}
		if res.Graph.Bounds.Truncated {
			fmt.Fprintf(w, "  ! graph truncated at budget (%s)\n", res.Graph.Bounds.TruncatedKind)
		}
	}

	if len(res.EvidenceGaps) > 0 {
		fmt.Fprintln(w, "\nEVIDENCE GAPS")
		for _, g := range res.EvidenceGaps {
			fmt.Fprintf(w, "  ! %s [%s]\n", g.Description, g.Category)
		}
	}

	if len(res.Recommendations) > 0 {
		fmt.Fprintln(w, "\nRECOMMENDATION")
		for _, r := range res.Recommendations {
			fmt.Fprintf(w, "  %s [%s] - %s\n", r.Action, r.Risk, r.Reason)
		}
		if res.Check != "" {
			fmt.Fprintf(w, "  check: %s\n", res.Check)
		}
	}

	renderExplanation(w, explanation)

	fmt.Fprintf(w, "\n%d observations · %d sources · %s",
		len(res.Observations), len(res.Meta.SourcesHit), res.Meta.Duration.Round(time.Millisecond))
	if res.Meta.RecordID != "" {
		fmt.Fprintf(w, "\nrecord: %s (replay with: kubetective replay <incident-id>)", res.Meta.RecordID)
		if res.Incident != nil && len(res.Hypotheses) > 0 {
			fmt.Fprint(w, "\nwrong answer? kubetective report <incident-id>")
		}
	}
	fmt.Fprintln(w)
	return nil
}

// renderExplanation keeps the AI synthesis apart from the deterministic verdict.
// The confidence of the model is never confused with the one of the engine.
func renderExplanation(w io.Writer, explanation *llm.Explanation) {
	if explanation != nil {
		fmt.Fprintln(w, "\nAI SYNTHESIS (non-authoritative)")
		fmt.Fprintf(w, "  Summary: %s\n", explanation.Summary)
		fmt.Fprintf(w, "  %s\n", explanation.Explanation)
		if explanation.Uncertainty != "" {
			fmt.Fprintf(w, "  Uncertainty: %s\n", explanation.Uncertainty)
		}
		if len(explanation.FollowUps) > 0 {
			fmt.Fprintf(w, "  Follow-ups: %s\n", stringsJoin(explanation.FollowUps, "; "))
		}
		if explanation.RecommendedAction != nil {
			fmt.Fprintf(w, "  Suggested action: %s\n", *explanation.RecommendedAction)
		}
		fmt.Fprintf(w, "  Model confidence: %.0f%% (engine confidence above is authoritative)\n", explanation.ConfidenceInOwnAnswer*100)
	}
}

// card draws the incident header box. Every row is padded to one width taken
// from one constant, because the previous version hand-tuned four different
// format widths against a 50-character border and none of them matched — the
// verdict on the README's front page rendered with a stray "%" outside the box.
type card struct {
	w io.Writer
}

// cardWidth is the interior width, matching the rule drawn by top/bottom.
const cardWidth = 50

func newCard(w io.Writer) *card { return &card{w: w} }

func (c *card) top() {
	fmt.Fprintf(c.w, "╭%s╮\n", strings.Repeat("─", cardWidth))
}

func (c *card) bottom() {
	fmt.Fprintf(c.w, "╰%s╯\n", strings.Repeat("─", cardWidth))
}

// row renders " Label: value" padded to cardWidth, truncating the value rather
// than letting a long resource name break the box.
func (c *card) row(label, value string) {
	prefix := " " + label + ": "
	room := cardWidth - len([]rune(prefix))
	if room < 1 {
		room = 1
	}
	fmt.Fprintf(c.w, "│%s%-*s│\n", prefix, room, truncate(report.Visible(strings.Join(strings.Fields(value), " ")), room))
}

// renderJSON emits the complete InvestigationResult for scripting.
func renderJSON(w io.Writer, res any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(res)
}

// renderBenchmark prints the scenario gate table + confidence calibration.
// The validated temperature is persisted only when adopt is set.
// renderEvidence prints the hypotheses of each scenario with their score lines.
func renderEvidence(w io.Writer, suite *benchmark.SuiteResult) {
	for _, r := range suite.Results {
		fmt.Fprintf(w, "%s [%s]\n", r.Scenario, r.Status)
		if r.Output != nil && r.Output.Who != nil {
			fmt.Fprintf(w, "  who acts: %s. %s", r.Output.Who.Label(), r.Output.Who.Reason)
			if r.Who != benchmark.WhoRight {
				fmt.Fprintf(w, " [%s]", r.Who)
			}
			fmt.Fprintln(w)
		}
		if r.Output != nil && len(r.Output.Recommendations) > 0 {
			fmt.Fprintf(w, "  next: %s\n  check: %s\n", r.Output.Recommendations[0].Action, r.Output.Check)
		}
		if r.Output == nil || len(r.Output.Hypotheses) == 0 {
			fmt.Fprint(w, "  no hypothesis\n\n")
			continue
		}
		for i := range r.Output.Hypotheses {
			h := &r.Output.Hypotheses[i]
			if h.Score == nil {
				continue
			}
			fmt.Fprintf(w, "  %3.0f%%  %s: %s (%s)\n", h.Score.Score*100, h.Category, h.Claim, h.Status)
			for _, l := range h.Score.Lines {
				fmt.Fprintf(w, "       %+4.0f  %s\n", l.Delta, l.Label)
			}
		}
		fmt.Fprintln(w)
	}
}

func renderBenchmark(suite *benchmark.SuiteResult, adopt bool) error {
	w := os.Stdout
	results := suite.Results
	fmt.Fprintf(w, "%-28s %-8s %-9s %-7s %s\n", "SCENARIO", "STATUS", "SCORE", "TIME", "FAILURES")
	total, passed, gateFailures := 0, 0, 0
	for _, r := range results {
		total++
		status, score := "PASS", fmt.Sprintf("%.0f%%", r.Score*100)
		if r.Score == 0 {
			score = "-"
		}
		switch {
		case r.Passed:
			passed++
		case !r.GateFailed():
			status = "MISS*" // hard set: reported, never a gate failure
		default:
			status = "FAIL"
			gateFailures++
		}
		fmt.Fprintf(w, "%-28s %-8s %-9s %-7s %s\n", r.Scenario, status, score, r.Duration.Round(time.Millisecond), stringsJoin(r.Reasons, "; "))
	}
	fmt.Fprintf(w, "\n%d/%d scenarios passed", passed, total)
	if adv := advisoryCount(results); adv > 0 {
		fmt.Fprintf(w, " (%d hard-set scenario(s) marked * are advisory: they calibrate, they do not gate)", adv)
	}
	fmt.Fprintln(w)
	if t := suite.Who(); t.Right+t.Unclear+t.Wrong > 0 {
		fmt.Fprintf(w, "who acts:      %d right, %d unclear, %d wrong (only wrong ones fail the gate)\n", t.Right, t.Unclear, t.Wrong)
	}

	// Robustness gates: sensitivity to evidence that matters, insensitivity to
	// evidence that does not.
	if rb := suite.Robustness; rb != nil {
		mp, mt := rb.MutationTotals()
		np, nt := rb.NoiseTotals()
		if mt > 0 {
			fmt.Fprintf(w, "mutation gate: %d/%d causal claims held (verdict moves when its evidence is removed)\n", mp, mt)
			for _, r := range results {
				for _, m := range rb.Mutations[r.Scenario] {
					if !m.Passed {
						fmt.Fprintf(w, "  FAIL %s/%s: %s\n", r.Scenario, m.Name, stringsJoin(m.Reasons, "; "))
					}
				}
			}
		}
		fmt.Fprintf(w, "noise gate:    %d/%d verdicts held under %d irrelevant observations\n", np, nt, rb.NoiseN)
		for _, n := range rb.Noise {
			if !n.Stable {
				fmt.Fprintf(w, "  FAIL %s: %s\n", n.Scenario, n.Reason)
			}
		}
	}

	if c := suite.Calibration; c != nil {
		fmt.Fprintf(w, "calibration: %d ground-truth points (%d incorrect), accuracy %.0f%% - ECE %.1f%% @T=%.0f → ECE %.1f%% @T=%.1f\n",
			c.Points, incorrectCount(suite), c.Accuracy*100, c.DefaultECE*100, score.DefaultTemperature, c.ECE*100, c.Temperature)
		if l := suite.LOO; l != nil {
			// The decision runs on out-of-sample proper scoring rules; ECE is
			// printed because it is the interpretable number, not because
			// anything hangs on it.
			fmt.Fprintf(w, "  hardening: out-of-sample NLL %.4f vs %.4f, Brier %.4f vs %.4f (default T=%.0f) → candidate T=%.1f\n",
				l.LOONLL, l.DefaultNLL, l.LOOBrier, l.DefaultBrier, score.DefaultTemperature, l.Temperature)
			fmt.Fprintf(w, "             LOO ECE %.1f%% (reported; binned, so it does not gate adoption)\n", l.LOOECE*100)
			if !l.Adopt {
				fmt.Fprintf(w, "  not adopted: %s\n", l.RefusalReason)
				fmt.Fprintf(w, "  engine stays at the default T=%.0f\n", score.DefaultTemperature)
			}
		}
		// Calibration rule: ECE > 0.1 → displayed confidence is dampened
		// toward the conservative 50% default.
		if c.DefaultECE > 0.10 {
			fmt.Fprintf(w, "  warning: ECE %.1f%% exceeds 10%% - displayed confidence dampened toward 50%% (score.Dampen)\n", c.DefaultECE*100)
		}
	}

	if gateFailures > 0 {
		return fmt.Errorf("benchmark gate: %d scenario(s) failed", gateFailures)
	}

	// Calibration hardening: adopt a leave-one-out-validated temperature,
	// persisted for every future invocation - but only when the gate passed
	// and the user asked for it (--adopt). A plain benchmark run must not
	// change the confidence every later investigation shows.
	adoptCalibration(w, suite, adopt)
	return nil
}

// advisoryCount counts hard-set scenarios in the suite.
func advisoryCount(results []benchmark.Result) int {
	n := 0
	for _, r := range results {
		if r.Advisory {
			n++
		}
	}
	return n
}

// incorrectCount reports how many truth-carrying scenarios the engine got
// wrong — the signal calibration actually needs.
func incorrectCount(suite *benchmark.SuiteResult) int {
	if suite.LOO != nil {
		return suite.LOO.Incorrect
	}
	return 0
}

// adoptCalibration persists a validated temperature. It is the single place
// the engine's operating temperature can change, and it defers entirely to
// score.CalibrateLOO's Adopt decision — no call site re-implements the rule.
// Writes nothing when adoption was refused, or when persist is false (then
// it only says how to persist the validated value).
func adoptCalibration(w io.Writer, suite *benchmark.SuiteResult, persist bool) {
	l := suite.LOO
	if l == nil || !l.Adopt {
		return
	}
	if !persist {
		fmt.Fprintf(w, "calibrated temperature T=%.1f validated, not persisted (re-run with --adopt to use it)\n", l.Temperature)
		return
	}
	if err := config.Save(config.Config{Temperature: l.Temperature}); err != nil {
		fmt.Fprintf(w, "warning: calibrated T=%.1f validated but could not be persisted: %v\n", l.Temperature, err)
		return
	}
	score.SetTemperature(l.Temperature)
	fmt.Fprintf(w, "adopted calibrated temperature T=%.1f (persisted to %s)\n", l.Temperature, config.Path())
}

// renderDoctor prints the doctor report; exits non-zero only on failures.
func renderDoctor(rep *diag.Report) error {
	return renderDoctorReport(os.Stdout, rep)
}

// renderDoctorReport is the testable core: exit behavior is a returned
// error, output goes to the given writer.
func renderDoctorReport(w *os.File, rep *diag.Report) error {
	fmt.Fprintf(w, "kubetective %s\n", rep.EngineVersion)
	n := 0
	for _, c := range rep.Checks {
		if n > 0 {
			fmt.Fprintln(w)
		}
		n++
		fmt.Fprintf(w, "  %s  %s\n", c.Level, c.Name)
		fmt.Fprintf(w, "       %s\n", strings.ReplaceAll(c.Detail, "\n", "\n       "))
	}
	fmt.Fprintln(w)
	if rep.Failing() {
		return fmt.Errorf("doctor found failures - see the FAIL checks above")
	}
	if rep.Limited() {
		fmt.Fprintln(w, "no failures. See access above: some causes may not be found")
		return nil
	}
	fmt.Fprintln(w, "all checks passed")
	return nil
}

func stringsJoin(parts []string, sep string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += p
	}
	return out
}

func topHypothesis(res *api.InvestigationResult) *model.Hypothesis {
	return score.Top(res.Hypotheses)
}

func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n-1]) + "…"
}

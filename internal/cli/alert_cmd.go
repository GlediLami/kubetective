package cli

import (
	contextPkg "context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/alertgroup"
	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/reply"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/pkg/api"
)

// parseAlertPayload loads and parses the payload into an investigation seed,
// turning provider quirks into actionable errors.
func parseAlertPayload(typeStr, file string) (*alert.Payload, error) {
	kind := alertKindFromString(typeStr)
	if kind != alert.Alertmanager && kind != alert.PagerDuty && kind != alert.Grafana && kind != alert.Slack {
		return nil, fmt.Errorf("alert requires a provider type: alertmanager, pagerduty, grafana, or slack (got %q)", typeStr)
	}
	body, err := readAlertPayload(file)
	if err != nil {
		return nil, err
	}
	p, err := alert.Parse(kind, body)
	if err != nil {
		if err == alert.ErrNoTarget {
			return nil, fmt.Errorf("%s alert: no Kubernetes target in the payload - add a pod, deployment or namespace label (Alertmanager, Grafana), a resource name in the incident title (PagerDuty), or kind/name text (Slack)", typeStr)
		}
		return nil, err
	}
	return p, nil
}

func replyConfig(st config.Settings) reply.Config {
	a := st.Alerts.WithEnv()
	return reply.Config{
		SlackToken: a.SlackToken, SlackChannel: a.SlackChannel,
		PagerDutyToken: a.PagerDutyToken, PagerDutyFrom: a.PagerDutyFrom,
	}
}

// newAlertCmd is the inbound integration surface (roadmap v1.0): it turns a
// PagerDuty / Grafana / Slack webhook payload into an investigation. Zero
// API keys - the payload is parsed locally, the engine uses its existing
// cluster access, and the opt-in completion webhook reports back out.
func newAlertCmd() *cobra.Command {
	var (
		alertType     string
		file          string
		since         time.Duration
		format        string
		details       bool
		noLogs        bool
		namespace     string
		kubeconfig    string
		context       string
		prometheusURL string
		lokiURL       string
		gitRepo       string
		answer        bool
		gate          exitGate
	)
	cmd := &cobra.Command{
		Use:   "alert [alertmanager|pagerduty|grafana|slack]",
		Short: "Investigate from a webhook alert payload (Alertmanager, PagerDuty, Grafana, Slack)",
		Long: `Parses an Alertmanager / PagerDuty / Grafana / Slack webhook payload (stdin or --file)
and investigates the Kubernetes target it names - with zero API keys: the
payload is parsed locally, the engine uses its existing cluster access, and
the opt-in completion webhook reports the result back out.

  echo '{...pagerduty...}' | kubetective alert pagerduty
  kubetective alert grafana --file=alert.json --format=json
  echo '{"text":"deployment/checkout since=2h"}' | kubetective alert slack

With --reply the verdict is posted where the alert came from: the Slack thread
of the alert, the notes of the PagerDuty incident, or the slash command. Set
KUBETECTIVE_BASE_URL to add a link to the web console. See docs/alerts.md for
the tokens. To receive webhooks directly, run
"kubetective serve" with KUBETECTIVE_ALERT_TOKEN set.

Supported payload fields (see docs/alerts.md): Alertmanager and Grafana
workload labels (pod, deployment, namespace, ...), PagerDuty incident titles carrying a resource,
and Slack slash-command text ("deployment/checkout since=2h"). Alerts
without a Kubernetes target fail with a readable error instead of guessing.

A notification of Alertmanager or Grafana can hold alerts about several targets.
Up to 10 of them are investigated, and the answer names the common cause, which
alerts it explains and which it does not explain.`,
		Args: cobra.MaximumNArgs(1),
		RunE: gate.wrap(func(cmd *cobra.Command, args []string) error {
			if err := checkFormat(format); err != nil {
				return err
			}
			if len(args) == 1 {
				alertType = args[0]
			}
			p, err := parseAlertPayload(alertType, file)
			if errors.Is(err, alert.ErrNotFiring) {
				fmt.Fprintln(textErr(cmd), "note: nothing to do,", err)
				return nil
			}
			if err != nil {
				return err
			}
			choice, err := chooseCluster(kubeconfig, context)
			if err != nil {
				return fmt.Errorf("connect to cluster: %w", err)
			}
			st := choice.settings
			// Window precedence: --since flag > payload-derived (Slack
			// command text) > settings > engine default.
			window := since
			if !cmd.Flags().Changed("since") {
				window = p.Window
			}
			if window == 0 {
				if st.Since != "" {
					if d, derr := time.ParseDuration(st.Since); derr == nil {
						window = d
					}
				}
			}
			if window == 0 {
				window = 30 * time.Minute
			}
			opts := investigateOptions{
				noLogs:        noLogs,
				kubeconfig:    kubeconfig,
				context:       context,
				prometheusURL: prometheusURL,
				lokiURL:       lokiURL,
				gitRepo:       gitRepo,
			}
			baseURL := ""
			if answer { // a wrong URL is found before the cluster is asked
				if baseURL, err = st.Alerts.WithEnv().CheckedBaseURL(); err != nil {
					return err
				}
			}
			cluster := clusterReader(kubeconfig, context)
			p = alertgroup.FindNodes(cmd.Context(), p, cluster)
			unplaced := report.Unplaced(p.Unplaced())
			if p.Target.Name == "" {
				if answer {
					sendAnswer(cmd, st, p, unplaced, "")
				}
				return errors.New(unplaced)
			}
			one := func(ctx contextPkg.Context, target model.ResourceRef, f *model.FiringAlert) (*api.InvestigationResult, error) {
				if target.Namespace == "" && namespace != "" && target.Kind != "node" {
					target.Namespace = namespace
				}
				opts := opts
				opts.alert = f
				return runInvestigationPipeline(ctx, target, window, opts)
			}
			if len(p.Targets()) > 1 {
				ans, err := alertgroup.Run(cmd.Context(), p, alertgroup.Options{Investigate: one, Pod: cluster.Pod, Budget: cliBudget})
				if err != nil {
					return err
				}
				if answer {
					sendAnswer(cmd, st, p, report.Group(ans.Group, ans.Results[0].Meta, nil), groupLink(baseURL, ans.Group))
				}
				return gate.finishAll(renderGroup(textOut(cmd), format, details, choice, ans), ans.Results, ans.Missing)
			}
			res, err := one(cmd.Context(), p.Target, p.Firing())
			if err != nil {
				return err
			}
			if more := strings.TrimSpace(complete(p, factsOf(p, res), "")); more != "" {
				fmt.Fprintln(textErr(cmd), "note:", more)
			}
			if answer {
				sendAnswer(cmd, st, p, plainAnswer(p, res), report.Link(baseURL, res))
			}
			shown := res
			if format == "text" {
				shown = choice.forTerminal(res)
			}
			return gate.finish(render(textOut(cmd), format, details, shown), res)
		}),
	}
	cmd.Flags().StringVar(&file, "file", "", "payload file (default: read stdin; use - for stdin)")
	cmd.Flags().DurationVar(&since, "since", 0, "investigation window (overrides the payload window)")
	cmd.Flags().StringVar(&format, "format", "text", formatHelp)
	cmd.Flags().BoolVar(&details, "details", false, detailsHelp)
	cmd.Flags().BoolVar(&answer, "reply", false, "post the verdict where the alert came from (needs tokens, see docs/alerts.md)")
	gate.register(cmd)
	cmd.Flags().BoolVar(&noLogs, "no-logs", false, "skip container log collection")
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "kubernetes namespace (scopes a target without one)")
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "path to kubeconfig (default: KUBECONFIG or ~/.kube/config)")
	cmd.Flags().StringVar(&context, "context", "", "kubeconfig context to use")
	cmd.Flags().StringVar(&prometheusURL, "prometheus-url", "", "Prometheus base URL (or KUBETECTIVE_PROMETHEUS env)")
	cmd.Flags().StringVar(&lokiURL, "loki-url", "", "Grafana Loki base URL (or KUBETECTIVE_LOKI_URL env)")
	cmd.Flags().StringVar(&gitRepo, "git-repo", "", "path to the manifests git checkout (or KUBETECTIVE_GIT_REPO env)")
	return cmd
}

// cliBudget is the time for the targets of one notification. Nobody waits on the
// other side, unlike with a webhook.
const cliBudget = 5 * time.Minute

// sendAnswer replies to the alert. The verdict is printed even when nobody could
// be told.
func sendAnswer(cmd *cobra.Command, st config.Settings, p *alert.Payload, text, link string) {
	where, err := reply.New(replyConfig(st)).SendWithLink(cmd.Context(), p, text, link)
	if u := (alert.Unsure{}); errors.As(err, &u) {
		fmt.Fprintln(textErr(cmd), "note: not sure if the reply was posted:", err)
		return
	} else if err != nil {
		fmt.Fprintln(textErr(cmd), "note: reply not sent:", err)
		return
	}
	fmt.Fprintln(textErr(cmd), "note: replied to", where)
}

func groupLink(baseURL string, g *model.AlertGroup) string {
	if len(g.Causes) == 0 || g.Causes[0].Record == "" {
		return ""
	}
	return report.Link(baseURL, &api.InvestigationResult{Meta: model.ResultMeta{RecordID: g.Causes[0].Record}})
}

// renderGroup prints the answer for all alerts, and below it the report about the
// first target.
func renderGroup(w io.Writer, format string, details bool, choice clusterChoice, ans *alertgroup.Answer) error {
	first := *ans.Results[0]
	first.AlertGroup = ans.Group
	switch format {
	case "json":
		return render(w, format, details, &first)
	case "markdown":
		if _, err := io.WriteString(w, report.GroupMarkdown(ans.Group)); err != nil {
			return err
		}
	default:
		if _, err := fmt.Fprintf(w, "%s\n\nReport about the first target:\n\n", choice.inCommands(report.Group(ans.Group, first.Meta, nil))); err != nil {
			return err
		}
		return render(w, format, details, choice.forTerminal(&first))
	}
	return render(w, format, details, &first)
}

// readPayload loads the webhook body from --file or stdin.
func readAlertPayload(file string) ([]byte, error) {
	if file == "-" {
		file = ""
	}
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read alert payload: %w", err)
		}
		return b, nil
	}
	b, err := io.ReadAll(os.Stdin)
	if err != nil {
		return nil, fmt.Errorf("read alert payload from stdin: %w", err)
	}
	return b, nil
}

func alertKindFromString(s string) alert.Kind {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "pagerduty", "pd":
		return alert.PagerDuty
	case "alertmanager", "am":
		return alert.Alertmanager
	case "grafana":
		return alert.Grafana
	case "slack":
		return alert.Slack
	}
	return alert.Kind(s)
}

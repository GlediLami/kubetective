package cli

import (
	"bufio"
	contextPkg "context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"

	"github.com/GlediLami/kubetective/internal/action"
	"github.com/GlediLami/kubetective/internal/alert"
	"github.com/GlediLami/kubetective/internal/collect"
	k8scollect "github.com/GlediLami/kubetective/internal/collect/kubernetes"
	"github.com/GlediLami/kubetective/internal/config"
	"github.com/GlediLami/kubetective/internal/memory"
	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/internal/record"
	"github.com/GlediLami/kubetective/internal/reply"
	"github.com/GlediLami/kubetective/internal/report"
	"github.com/GlediLami/kubetective/internal/scan"
	"github.com/GlediLami/kubetective/internal/server"
	"github.com/GlediLami/kubetective/pkg/api"
	"github.com/GlediLami/kubetective/scenarios"
)

// newServeCmd runs the REST API (v0.6: server mode). Operational maturity
// (v1.0): graceful shutdown on SIGINT/SIGTERM plus optional pprof endpoints.
func newServeCmd() *cobra.Command {
	var (
		listen      string
		kubeconfig  string
		kubeCtx     string
		enablePprof bool
		demoData    bool
		token       string
		noAuth      bool
		perMinute   int
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the web console and the REST API",
		Long: `Runs the web console on / and the REST API. The console reads recorded
incidents and never changes the cluster. Try it without a cluster:
kubetective serve --demo

Without a token everybody who reaches the port can read incidents and start
investigations. Set KUBETECTIVE_SERVER_TOKEN (or --auth-token, which other
users of the machine can see in the process list), and every request needs
"Authorization: Bearer <token>". The console asks for it. Use TLS in front of it.

  POST /v1/investigate   run an investigation
  GET  /v1/incidents     list recorded incidents
  GET  /v1/incidents/{id} read a full incident record
  GET  /v1/incidents/{id}/report  the record, analyzed by this version
  POST /v1/scan          rank everything that is broken right now
  GET  /openapi.json     description of this API
  GET  /healthz          liveness
  POST /v1/alerts/{alertmanager|grafana|pagerduty|slack}
                         investigate an alert and answer it in its thread.
                         Off unless KUBETECTIVE_ALERT_TOKEN (bearer token) or
                         KUBETECTIVE_SLACK_SIGNING_SECRET is set

Gracefully drains on SIGINT/SIGTERM. With --pprof, runtime profiling
endpoints are exposed under /debug/pprof/ (cpu/mem dumps for on-call
debugging - only enable when you need a profile).`,
		RunE: func(cmd *cobra.Command, args []string) error {
			guard, err := serverGuard(token, cmd.Flags().Changed("auth-token"), noAuth || demoData && token == "", perMinute)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			var rest *server.REST
			if demoData {
				dir, err := os.MkdirTemp("", "kubetective-demo-")
				if err != nil {
					return err
				}
				defer os.RemoveAll(dir)
				if rest, err = demoServer(dir, time.Now()); err != nil {
					return err
				}
				if !cmd.Flags().Changed("listen") {
					listen = "127.0.0.1:8080"
				}
				fmt.Printf("Sample incidents, no cluster. Open http://%s\n", listen)
			} else {
				// Decided once: somebody who switches the current context while
				// the server runs must not move the alerts to another cluster.
				choice, err := chooseCluster(kubeconfig, kubeCtx)
				if err != nil {
					return fmt.Errorf("connect to cluster: %w", err)
				}
				kubeconfig, kubeCtx = choice.kubeconfig, choice.context
				custom, err := scanConditions(choice.settings.Scan)
				if err != nil {
					return err
				}
				collectors, client, clusterID, err := buildLiveCollectors(kubeconfig, kubeCtx, "", "", "")
				if err != nil {
					return err
				}
				live := newEngine(collectors...)
				rest = &server.REST{Inv: choice.investigator(live), Store: record.NewDefaultStore(), ClusterID: clusterID, Replay: replay}
				rest.ClusterUID = func(ctx contextPkg.Context) string { return k8scollect.ClusterUID(ctx, client) }
				rest.Scan = func(ctx contextPkg.Context, namespace string) (any, error) {
					return scan.Run(ctx, client, live, scan.Options{Dynamic: dynamicOf(collectors), CertPercent: certPercentOf(collectors), Namespace: namespace, Fallback: choice.homeNamespace(), Since: 30 * time.Minute, Custom: custom})
				}
				rest.UpgradeCheck = upgradeChecker(client)
				if rest.Alerts, err = alertEndpoint(ctx, kubeconfig, kubeCtx); err != nil {
					return err
				}
			}
			var handler http.Handler = rest.Handler()
			if enablePprof {
				mux := http.NewServeMux()
				mux.Handle("/", handler)
				mux.HandleFunc("/debug/pprof/", pprof.Index)
				mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
				mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
				mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
				mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
				handler = mux
			}

			if guard.Token == "" && !noAuth && !loopback(listen) {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: no login, and %s can be reached from other machines. Set KUBETECTIVE_SERVER_TOKEN, listen on 127.0.0.1:8080, or say --no-auth\n", listen)
			}
			srv := &http.Server{Addr: listen, Handler: guard.Wrap(handler), ReadHeaderTimeout: 10 * time.Second}
			errCh := make(chan error, 1)
			go func() {
				slog.Info("serve listening", "addr", listen, "pprof", enablePprof)
				errCh <- srv.ListenAndServe()
			}()

			select {
			case err := <-errCh:
				return err
			case <-ctx.Done():
			}
			slog.Info("shutting down (SIGINT/SIGTERM)")
			fmt.Println("shutting down gracefully (SIGINT/SIGTERM) ...")
			shutCtx, cancel := contextPkg.WithTimeout(contextPkg.Background(), 10*time.Second)
			defer cancel()
			if err := srv.Shutdown(shutCtx); err != nil {
				return fmt.Errorf("graceful shutdown: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&listen, "listen", ":8080", "listen address")
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "kubeconfig path")
	cmd.Flags().StringVar(&kubeCtx, "context", "", "kubeconfig context")
	cmd.Flags().BoolVar(&demoData, "demo", false, "show sample incidents without a cluster, on 127.0.0.1")
	cmd.Flags().StringVar(&token, "auth-token", "", "bearer token that every request needs (better: KUBETECTIVE_SERVER_TOKEN)")
	cmd.Flags().BoolVar(&noAuth, "no-auth", false, "run without a login, even when KUBETECTIVE_SERVER_TOKEN is set")
	cmd.Flags().IntVar(&perMinute, "rate-limit", 60, "investigations and scans per minute and client address (0 = no limit)")
	cmd.MarkFlagsMutuallyExclusive("auth-token", "no-auth")
	cmd.Flags().BoolVar(&enablePprof, "pprof", false, "expose pprof profiling endpoints on /debug/pprof/")
	return cmd
}

// serverGuard reads who may use the server.
func serverGuard(token string, given, noAuth bool, perMinute int) (*server.Guard, error) {
	if perMinute < 0 {
		return nil, fmt.Errorf("--rate-limit cannot be negative")
	}
	if !given && !noAuth {
		token, given = os.LookupEnv("KUBETECTIVE_SERVER_TOKEN")
	}
	token = strings.TrimSpace(token)
	if given && token == "" {
		// A variable that was not filled in must not open the server.
		return nil, fmt.Errorf("the server token is empty. Set one, unset KUBETECTIVE_SERVER_TOKEN, or say --no-auth")
	}
	return &server.Guard{Token: token, PerMinute: perMinute}, nil
}

// loopback reports whether only this machine can reach the address.
func loopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	ip := net.ParseIP(host)
	return err == nil && (host == "localhost" || ip != nil && ip.IsLoopback())
}

// demoServer serves the recordings of the demo command from dir.
func demoServer(dir string, now time.Time) (*server.REST, error) {
	for i, d := range demos {
		data, err := scenarios.Demo.ReadFile(d.dir + "/record.jsonl")
		if err != nil {
			return nil, err
		}
		id := fmt.Sprintf("incident-%d-demo-%s", now.Add(-time.Duration(i*47+3)*time.Minute).Unix(), d.name)
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), data, 0o600); err != nil {
			return nil, err
		}
	}
	// A replay engine without records answers investigations with an error,
	// which the console never asks for in demo mode.
	return &server.REST{Inv: newEngine(), Store: record.NewStore(dir), Replay: replay, Demo: true}, nil
}

// alertEndpoint wires the alert webhooks to the live pipeline and the reply
// channels. It returns nil when no secret is configured.
func alertEndpoint(ctx contextPkg.Context, kubeconfig, kubeCtx string) (*server.Alerts, error) {
	choice, err := chooseCluster(kubeconfig, kubeCtx)
	if err != nil {
		return nil, fmt.Errorf("connect to cluster: %w", err)
	}
	st := choice.settings
	secrets := st.Alerts.WithEnv()
	baseURL, err := secrets.CheckedBaseURL()
	if err != nil {
		return nil, err
	}
	answers := reply.New(replyConfig(st))
	a := &server.Alerts{
		Token:              secrets.Token,
		SlackSigningSecret: secrets.SlackSigningSecret,
		Handle: func(ctx contextPkg.Context, p *alert.Payload) error {
			window := p.Window
			if window == 0 {
				window = 30 * time.Minute
				if d, err := time.ParseDuration(st.Since); err == nil && d > 0 {
					window = d
				}
			}
			res, err := runInvestigationPipeline(ctx, p.Target, window, investigateOptions{kubeconfig: kubeconfig, context: kubeCtx, alert: p.Firing()})
			if err != nil {
				// The person or channel that asked should not wait for nothing.
				// The investigation may have failed because its time ran out.
				rctx, cancel := contextPkg.WithTimeout(contextPkg.WithoutCancel(ctx), 30*time.Second)
				defer cancel()
				if _, rerr := answers.Send(rctx, p, report.Failed(p.Firing(), p.Target)); rerr != nil && !errors.Is(rerr, reply.ErrNowhere) {
					slog.Warn("reply not sent", "error", rerr)
				}
				return err
			}
			where, err := answers.SendWithLink(ctx, p, report.Plain(res), report.Link(baseURL, res))
			if errors.Is(err, reply.ErrNowhere) {
				slog.Info("alert investigated, no reply channel configured", "target", p.Target.String())
				return nil
			}
			if err == nil {
				slog.Info("alert answered", "target", p.Target.String(), "where", where)
			}
			return err
		},
	}
	if !a.Enabled() {
		return nil, nil
	}
	a.Start(ctx)
	return a, nil
}

// newMCPCmd runs the Model Context Protocol server over stdio (thin
// wrapper over the same pipeline).
func newMCPCmd() *cobra.Command {
	var (
		kubeconfig string
		kubeCtx    string
	)
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run the MCP server over stdio (Model Context Protocol)",
		Long: `Runs a minimal MCP server (JSON-RPC 2.0 over stdio) exposing
read-only tools: investigate, scan, replay, list_incidents, read_incident,
action_preview. Remediation stays human-gated in the CLI - there is
deliberately no apply tool.

It starts without a cluster too. investigate and scan connect when they are
called and say what is missing if they cannot.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			mcp := newMCPServer(kubeconfig, kubeCtx)
			sc := bufio.NewScanner(os.Stdin)
			sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
			w := bufio.NewWriter(os.Stdout)
			for sc.Scan() {
				out, err := mcp.HandleMessage(sc.Bytes())
				if err != nil {
					return err
				}
				if out != nil {
					w.Write(append(out, '\n'))
					w.Flush()
				}
			}
			return sc.Err()
		},
	}
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "kubeconfig path")
	cmd.Flags().StringVar(&kubeCtx, "context", "", "kubeconfig context")
	return cmd
}

// investigatorFunc lets a function serve as an api.Investigator.
type investigatorFunc func(ctx contextPkg.Context, req *api.InvestigationRequest) (*api.InvestigationResult, error)

func (f investigatorFunc) Investigate(ctx contextPkg.Context, req *api.InvestigationRequest) (*api.InvestigationResult, error) {
	return f(ctx, req)
}

// newMCPServer wires the MCP tools. An MCP client starts the server before
// anyone knows whether a cluster is configured, so the connection is made by
// the first tool that needs it. A failed attempt is not kept: the next call
// tries again and picks up a fixed kubeconfig. Messages are handled one at a
// time, so this needs no lock.
func newMCPServer(kubeconfig, kubeCtx string) *server.MCPServer {
	store := record.NewDefaultStore()
	mcp := &server.MCPServer{
		Store: store,
		Replay: func(ctx contextPkg.Context, incidentID string, target model.ResourceRef) (*api.InvestigationResult, error) {
			inc, err := store.Load(incidentID)
			if err != nil {
				return nil, err
			}
			return newEngine(record.NewReplayCollector(inc.Observations)).Investigate(ctx, &api.InvestigationRequest{Target: target})
		},
	}
	var (
		live       api.Investigator
		client     kubernetes.Interface
		collectors []collect.Collector
		fallback   string // the namespace of a scan that may not read all
		custom     scan.Conditions
	)
	connect := func() error {
		if live != nil {
			return nil
		}
		choice, err := chooseCluster(kubeconfig, kubeCtx)
		if err != nil {
			return fmt.Errorf("no cluster connection: check KUBECONFIG, --kubeconfig and --context (recorded incidents work without one): %w", err)
		}
		cs, c, clusterID, err := buildLiveCollectors(choice.kubeconfig, choice.context, "", "", "")
		if err != nil {
			return fmt.Errorf("no cluster connection: set KUBECONFIG or start the server with --kubeconfig (recorded incidents work without one): %w", err)
		}
		if custom, err = scanConditions(choice.settings.Scan); err != nil {
			return err
		}
		collectors, client, mcp.ClusterID = cs, c, clusterID
		live, fallback = choice.investigator(newEngine(cs...)), choice.homeNamespace()
		return nil
	}
	mcp.Inv = investigatorFunc(func(ctx contextPkg.Context, req *api.InvestigationRequest) (*api.InvestigationResult, error) {
		if err := connect(); err != nil {
			return nil, err
		}
		return live.Investigate(ctx, req)
	})
	mcp.Scan = func(ctx contextPkg.Context, namespace string) (any, error) {
		if err := connect(); err != nil {
			return nil, err
		}
		return scan.Run(ctx, client, live, scan.Options{Dynamic: dynamicOf(collectors), Namespace: namespace, Fallback: fallback, Since: 30 * time.Minute, Custom: custom})
	}
	mcp.UpgradeCheck = func(ctx contextPkg.Context, req server.UpgradeRequest) (any, error) {
		if err := connect(); err != nil {
			return nil, err
		}
		return upgradeChecker(client)(ctx, req)
	}
	return mcp
}

// newIncidentsCmd lists recorded incident ids (bare) and finds similar past
// incidents (`similar <id>`, incident memory v0.8).
func newIncidentsCmd() *cobra.Command {
	var topN int
	var cluster string
	var only incidentFilter
	list := &cobra.Command{
		Use:   "list",
		Short: "List recorded incidents, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			store := record.NewDefaultStore()
			ids, err := store.List()
			if err != nil {
				return err
			}
			if len(ids) == 0 {
				fmt.Println("no incidents recorded yet")
				return nil
			}
			if ids, err = only.apply(cmd.Context(), store, ids); err != nil {
				return err
			}
			if len(ids) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "no incidents match the filters")
				return nil
			}
			for _, id := range ids {
				fmt.Println(id)
			}
			return nil
		},
	}
	similar := &cobra.Command{
		Use:   "similar <incident-id>",
		Short: "Find similar past incidents (incident memory)",
		Long: `Ranks past incidents by how similar their failure shape is to the
given incident (Jaccard overlap of observation kinds: symptom set +
change set). Incident memory v0.8; --cluster scopes the search to one
cluster (multi-cluster memory v0.9).`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store := record.NewDefaultStore()
			matches, err := memory.Similar(store, args[0], topN, cluster)
			if err != nil {
				return err
			}
			if len(matches) == 0 {
				fmt.Printf("no similar past incidents for %s\n", args[0])
				return nil
			}
			for _, m := range matches {
				fmt.Printf("%-40s overlap %.0f%% (%s) target=%s cluster=%s\n", m.IncidentID, m.Overlap*100, memory.Describe(m.Overlap), m.Target, m.Cluster)
			}
			return nil
		},
	}
	similar.Flags().IntVar(&topN, "top", 5, "maximum matches to show (0 = all)")
	similar.Flags().StringVar(&cluster, "cluster", "", "only compare incidents from this cluster id (default: all clusters)")

	var (
		searchTarget   string
		searchCluster  string
		searchAnalyzer string
		searchSeverity string
		searchSince    string
		searchUntil    string
		searchLimit    int
	)
	search := &cobra.Command{
		Use:   "search",
		Short: "Search recorded incidents (incident memory v2 precursor)",
		Long: `Filters the incident store by target, cluster, analyzer, minimum
severity, and time window. Memory-before-AI: the same store that powers
'similar' and 'replay', scanned linearly (the documented scale boundary).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			q := record.SearchQuery{
				Target:   searchTarget,
				Cluster:  searchCluster,
				Analyzer: searchAnalyzer,
				Severity: model.Severity(searchSeverity),
				Limit:    searchLimit,
			}
			if searchSince != "" {
				d, err := time.ParseDuration(searchSince)
				if err != nil {
					return fmt.Errorf("invalid --since: %v", err)
				}
				q.Since = time.Now().Add(-d)
			}
			if searchUntil != "" {
				d, err := time.ParseDuration(searchUntil)
				if err != nil {
					return fmt.Errorf("invalid --until: %v", err)
				}
				q.Until = time.Now().Add(-d)
			}
			hits, err := record.NewDefaultStore().Search(q)
			if err != nil {
				return err
			}
			if len(hits) == 0 {
				fmt.Println("no incidents match the filters")
				return nil
			}
			for _, h := range hits {
				fmt.Println(h)
			}
			return nil
		},
	}
	search.Flags().StringVar(&searchTarget, "target", "", "substring match on the investigated target (e.g. checkout)")
	search.Flags().StringVar(&searchCluster, "cluster", "", "substring match on the cluster id")
	search.Flags().StringVar(&searchAnalyzer, "analyzer", "", "substring match on a finding analyzer (oom, crashloop, ...)")
	search.Flags().StringVar(&searchSeverity, "severity", "", "minimum severity: INFO | WARNING | HIGH | CRITICAL")
	search.Flags().StringVar(&searchSince, "since", "", "only incidents newer than now-<duration> (e.g. 24h)")
	search.Flags().StringVar(&searchUntil, "until", "", "only incidents older than now-<duration>")
	search.Flags().IntVar(&searchLimit, "limit", 20, "maximum results (0 = all)")

	cmd := &cobra.Command{
		Use:   "incidents",
		Short: "List recorded incidents",
		Args:  cobra.NoArgs,
		RunE:  list.RunE,
	}
	only.flags(cmd)
	only.flags(list)
	cmd.AddCommand(newIncidentsRmCmd(), newIncidentsPruneCmd())
	var resolvedBy string
	resolve := &cobra.Command{
		Use:   "resolve <incident-id> <what fixed it>",
		Short: "Write down what fixed an incident",
		Long: `Appends what fixed an incident to its record. The next report with the same
cause on the same workload shows it under SEEN BEFORE. A fix applied with
"kubetective action --apply" is recorded without this command.`,
		Example: `  kubetective incidents resolve incident-1786145202-checkout "rolled back 9f2c1a7"`,
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			note := strings.TrimSpace(strings.Join(args[1:], " "))
			if note == "" {
				return fmt.Errorf("say what fixed the incident")
			}
			if err := record.NewDefaultStore().Resolve(args[0], model.Resolution{Note: note, By: resolvedBy, At: time.Now().UTC()}); err != nil {
				return fmt.Errorf("resolve %q: %w", args[0], err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "noted for %s\n", args[0])
			return nil
		},
	}
	resolve.Flags().StringVar(&resolvedBy, "by", "", "who fixed it (optional)")
	cmd.AddCommand(resolve)
	cmd.AddCommand(list)
	cmd.AddCommand(similar)
	cmd.AddCommand(search)
	return cmd
}

// newActionCmd is the Phase 3/4 remediation surface:
// preview is the default and touches nothing; --apply executes ONE action
// after explicit --yes approval, and appends an audit record.
func newActionCmd() *cobra.Command {
	var (
		applyID    string
		yes        bool
		kubeconfig string
		kubeCtx    string
		userName   string
	)
	cmd := &cobra.Command{
		Use:   "action <incident-id>",
		Short: "Preview or apply remediation actions for an incident",
		Long: `Deterministic, evidence-linked actions for a recorded incident
(phases 3-4 of the remediation model).

Default: PREVIEW - read-only, contacts no cluster, prints the diff-style
plan (kubectl equivalents, risk, evidence) and the cluster that --apply
would change.

Apply:  --apply <action-id> --yes
        executes the single action on the cluster, unless the incident was
        recorded on another one, and appends an audit
        record (user, timestamp, resource, arguments, evidence, risk,
        approval, result) to the incident file.`,
		Example: `  kubetective action incident-1786145202-checkout
  kubetective action incident-1786145202-checkout --apply act-1a2b3c4d --yes`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store := record.NewDefaultStore()
			inc, err := store.Load(args[0])
			if err != nil {
				return fmt.Errorf("load incident %q: %w", args[0], err)
			}
			target, err := parseResourceRef(inc.Meta.Target, "")
			if err != nil {
				target = model.ResourceRef{Kind: "pod", Name: "scenario"}
			}
			res, err := newEngine(record.NewReplayCollector(inc.Observations)).Investigate(cmd.Context(), &api.InvestigationRequest{Target: target})
			if err != nil {
				return err
			}
			acts := action.Plan(res)
			choice, err := chooseCluster(kubeconfig, kubeCtx)
			if err != nil {
				return fmt.Errorf("choose cluster: %w", err)
			}

			if applyID == "" {
				return renderActionPreview(cmd.OutOrStdout(), acts, action.NoRollback(res), choice, inc.Meta)
			}

			// Apply path: approval required.
			if !yes {
				return fmt.Errorf("approval required: re-run with --yes to apply %q (preview above shows what it does)", applyID)
			}
			var chosen *action.Action
			for i := range acts {
				if acts[i].ID == applyID {
					chosen = &acts[i]
					break
				}
			}
			if chosen == nil {
				return fmt.Errorf("unknown action %q - preview lists the available action ids", applyID)
			}

			conn, err := choice.connect()
			if err != nil {
				return err
			}
			kc, derivedID := conn.client, conn.id
			note, err := choice.checkCluster(cmd.Context(), inc.Meta, conn)
			if err != nil {
				return fmt.Errorf("nothing was changed: %w", err)
			}
			if note != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "note: %s. Changing %s\n", note, choice.describe(derivedID))
			}
			if userName == "" {
				if u, uerr := user.Current(); uerr == nil {
					userName = u.Username
				} else {
					userName = "unknown"
				}
			}
			result, aerr := action.NewApplier(kc).Apply(cmd.Context(), *chosen)
			audit := action.NewAudit(userName, config.FirstNonEmpty(choice.namedID(), derivedID), inc.ID, *chosen, "explicit", result, errStr(aerr))
			slog.Info("action applied",
				"incident_id", inc.ID,
				"action_id", chosen.ID,
				"action_type", string(chosen.Type),
				"target", chosen.Target.String(),
				"context", choice.context,
				"user", userName,
				"result", result,
				"error", errStr(aerr),
			)
			if serr := (action.FileAuditSink{Dir: record.DefaultDir()}).AppendAudit(inc.ID, audit); serr != nil {
				fmt.Fprintf(os.Stderr, "note: audit record not written: %v\n", serr)
			}
			if aerr != nil {
				return fmt.Errorf("apply %s on %s: %w", chosen.ID, choice.describe(derivedID), aerr)
			}
			chosen.Check += choice.kubectlFlags()
			renderApplied(cmd.OutOrStdout(), *chosen, result)
			fmt.Fprintf(cmd.OutOrStdout(), "cluster: %s\n", choice.describe(derivedID))
			fmt.Fprintf(cmd.OutOrStdout(), "audit appended to incident %s\n", inc.ID)
			return nil
		},
	}
	cmd.Flags().StringVar(&applyID, "apply", "", "apply this action id (requires --yes)")
	cmd.Flags().BoolVar(&yes, "yes", false, "explicit human approval for --apply")
	cmd.Flags().StringVar(&kubeconfig, "kubeconfig", "", "kubeconfig path")
	cmd.Flags().StringVar(&kubeCtx, "context", "", "kubeconfig context")
	cmd.Flags().StringVar(&userName, "user", "", "operator identity for the audit record (default: OS user)")
	return cmd
}

func renderApplied(w io.Writer, a action.Action, result string) {
	fmt.Fprintf(w, "%s: %s\n", a.ID, result)
	if a.Check != "" {
		fmt.Fprintf(w, "This does not say that it worked. Check it: %s\n", a.Check)
	}
	if a.Warning != "" {
		fmt.Fprintf(w, "WARNING: %s\n", a.Warning)
	}
}

// renderActionPreview reads the kubeconfig to name the cluster, and contacts
// nothing.
func renderActionPreview(w io.Writer, acts []action.Action, none string, choice clusterChoice, recorded model.IncidentMeta) error {
	if len(acts) == 0 && none != "" {
		fmt.Fprintf(w, "no remediation actions - %s\n", none)
		return nil
	}
	if len(acts) == 0 {
		fmt.Fprintln(w, "no remediation actions - the investigation found nothing actionable")
		return nil
	}
	fmt.Fprintln(w, "ACTION PREVIEW (read-only - nothing has been applied)")
	flags := ""
	if conn, err := choice.connect(); err != nil {
		fmt.Fprintf(w, "  cluster: none (%v)\n\n", err)
	} else {
		fmt.Fprintf(w, "  cluster: %s\n", choice.describe(conn.id))
		flags = choice.kubectlFlags()
		if note, err := choice.sameCluster(recorded.ClusterID, conn); err != nil {
			fmt.Fprintf(w, "  WARNING: --apply will refuse, %v\n", err)
		} else if note != "" && recorded.ClusterUID != "" {
			fmt.Fprintln(w, "  --apply will ask this cluster for its UID, and refuse if the incident is from another one")
		} else if note != "" {
			fmt.Fprintf(w, "  note: %s\n", note)
		}
		fmt.Fprintln(w)
	}
	for _, a := range acts {
		fmt.Fprintf(w, "  %s  %s\n", a.ID, a.Type)
		fmt.Fprintf(w, "    target:  %s\n", a.Target)
		fmt.Fprintf(w, "    dry run: %s%s\n", a.DryRun, flags)
		fmt.Fprintf(w, "    risk:    %s\n", a.Risk)
		fmt.Fprintf(w, "    reason:  %s\n", a.Reason)
		if a.Warning != "" {
			fmt.Fprintf(w, "    WARNING: %s\n", a.Warning)
		}
		if len(a.EvidenceIDs) > 0 {
			fmt.Fprintf(w, "    evidence:%s\n", " "+strings.Join(a.EvidenceIDs, ", "))
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, choice.inCommands("apply with: kubetective action <incident-id> --apply <id> --yes"))
	return nil
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

# CLI reference

Run `kubetective <command> --help` for every flag.

| Command | Description |
|---|---|
| `kubetective demo [commit\|config\|upstream]` | A real report without a cluster (`--details`, `--format`) |
| `kubetective scan` | Rank everything that is broken right now: workloads, [updates of Flux and Argo CD](guide.md#failed-updates) that did not go in, and [custom resources](guide.md#custom-resources) that are not ready. With the cause and [who acts](guide.md#who-acts) (`-n`, `-A`, `--since`, `--max`, `--no-logs`, `--format`). Without `-n` it scans all namespaces, or the one of the context when the account may not read all. `-A` fails instead. `--state FILE` reports only problems that are not in the file yet, and updates it. The first scan with a file from v1.6 [counts old problems of the new kinds as known](guide.md#on-a-schedule). `--slack` posts the result to a channel. It reads the log of one pod per broken workload, and a cause can quote a line of it. The text for Slack leaves the quote out, unless you add `--slack-logs`. `--no-logs` reads no log. Below what is broken it lists [risks](guide.md#risks): webhooks that can block new pods, and certificates that are not renewed. They do not change the exit code. Read-only, writes no records |
| `kubetective upgrade-check [node/NAME]` | Say what will [block or hurt](guide.md#before-an-upgrade) when nodes are drained for an upgrade. It drains nothing (flags: `--selector`, `--to`, `--format=text\|json\|markdown`, `--exit-code[=blocks\|hurts]`, `--kubeconfig`, `--context`) |
| `kubetective investigate <resource>` | Run an investigation. Targets: `pod`, `deployment`, `statefulset`, `daemonset`, `job`, `cronjob`, `service`, `ingress`, `httproute`, `gateway`, `certificate`, [`hpa`](guide.md#an-autoscaler-without-its-target), `namespace`, [`node`](guide.md#nodes), and for [failed updates](guide.md#failed-updates) `kustomization`, `helmrelease`, `application` and the Flux sources (flags: `--since`, `--namespace`, `--no-logs`, `--details`, `--format=text\|json\|markdown`, `--exit-code[=severity]`, `--prometheus-url`, `--loki-url`, `--git-repo`, `--llm*`) |
| `kubetective changes` | List [what changed](guide.md#what-changed) in the cluster or a namespace in the last 3 hours: new versions, syncs, scaling, nodes, webhooks, network policies, quotas and CRDs (`-n`, `-A`, `--since`, `--around`, `--limit`, `--page`, `--format`, `--slack`). A list and no verdict. Read-only |
| `kubetective replay <incident-id>` | Re-run a recorded investigation through the current engine (deterministic; `--details`, `--format`, `--exit-code`) |
| `kubetective report <incident-id> --cause <text>` | Report a wrong answer: writes a copy without names and prints a link to a filled-in GitHub issue. Sends nothing |
| `kubetective sanitize <incident-id>` | Redact a record for sharing: pseudonymised identifiers, scrubbed free text, verdict preserved |
| `kubetective scenario new <incident-id>` | Draft a benchmark scenario from a recording: sanitises it, replays it, sweeps the evidence, and proposes mutations (`--name`, `--dir`, `--force`) |
| `kubetective incidents` | List recorded incident ids, newest first. `--status`, `--severity` and `--cluster` keep only exact matches |
| `kubetective incidents rm <id>...` | Remove single records. Prints them only, until you add `--yes` |
| `kubetective incidents prune --older-than 30d` | Remove old records, or with `--keep N` all but the newest. Prints them only, until you add `--yes` |
| `kubetective incidents similar <id> [--cluster <id>]` | Find similar past incidents (incident memory, Jaccard overlap; `--cluster` scopes the lookup to one cluster) |
| `kubetective incidents resolve <id> <what fixed it>` | Write down the fix. The next report with the same cause shows it |
| `kubetective alert <alertmanager\|pagerduty\|grafana\|slack>` | Investigate from a webhook alert payload. A payload with alerts about several targets gets [one answer](alerts.md#many-alerts-one-answer) (stdin or `--file`; `--reply` answers in the thread, `--details`, `--exit-code`) |
| `kubetective rules check <file>` | Check [your own rules](rules.md). `rules kinds` lists the facts they can use |
| `kubetective doctor` | Health check (version, config file, calibration, cluster connectivity, [what the account may read](guide.md#with-access-to-one-namespace), incident store, Prometheus/Loki reachability). `-n` picks the namespace to check. Exits non-zero on any failure. Missing rights are a warning as long as pods can be read in one namespace |
| `kubetective action <incident-id>` | Preview remediation actions (read-only; `--apply <id> --yes` to execute with approval). Prefers a revision [that is known to work](guide.md#how-the-score-works), and warns when it is not. Warns when Flux or Argo CD can undo the change. Names the cluster, and [refuses to change another one](configuration.md#which-cluster-is-used) than the incident was recorded on. An account in the cluster needs [rbac-actions.yaml](guide.md#ready-made-roles) for it |
| `kubetective benchmark [suite]` | Run the scenario suite gate. Exits 1 on any regression, and when it names the wrong side for [who acts](guide.md#who-acts). `--filter oom` runs a part of it, `--verbose` prints the evidence |
| `kubetective evaluate [suite]` | Markdown evaluation report (per-category accuracy, calibration, FP check) |
| `kubetective serve --listen 127.0.0.1:8080` | Web console and REST API server, and alert webhooks when a token is set (see [alerts](alerts.md)). Set `KUBETECTIVE_SERVER_TOKEN` for a [login](api.md#login-and-limits). `--rate-limit` sets the investigations and scans per minute and address |
| `kubetective serve --demo` | The web console with three sample incidents, no cluster needed |
| `kubetective mcp` | MCP server over stdio (read-only tools) |
| `kubetective version` | Print the engine version |

The text output is [short](guide.md#the-report): cause, who acts, the strongest facts, next step,
a command to check it, and what was not checked. `--details` prints everything. It changes only
the text format.

`--rules FILE` loads [your own rules](rules.md) for any command that investigates.

Commands that connect take `--context` and `--kubeconfig`. Without them they use
`KUBETECTIVE_CONTEXT`, then the settings file, then the current context. An unknown
context is an error. See [which cluster is used](configuration.md#which-cluster-is-used).

Exit codes: 0 on success, 1 on an error. With `--exit-code`: 2 when the verdict
reaches the severity, 3 when there is no verdict because the cluster or the
target could not be read or does not exist.

# Configuration

KubeTective reads kubeconfig the same way kubectl does (`--kubeconfig`, `KUBECONFIG`,
or `~/.kube/config`).

## Which cluster is used

Every command that connects chooses the cluster in the same order:

1. `--context`
2. `KUBETECTIVE_CONTEXT`
3. `context:` in `kubetective.yaml`
4. the current context of the kubeconfig

The file is chosen in this order: `--kubeconfig`, `KUBECONFIG`, `kubeconfig:` in
`kubetective.yaml`, `~/.kube/config`.

The chosen context also selects the profile under `clusters:`, the default namespace
and the cluster name in answers to alerts. This holds for `investigate`, `scan`, `changes`,
`alert`, `serve`, `mcp`, `doctor` and `action`. `serve` chooses once, when it starts.

A context that is not in the kubeconfig is an error:

```
context "nope" is not in the kubeconfig (it has prod, staging)
```

The report in the terminal prints commands for you to run. If you chose another context or
kubeconfig than the current one, every command has it:

```
CHECK: kubectl --context staging rollout status deployment/checkout -n prod
```

The commands in Slack, PagerDuty, Markdown, JSON and MCP do not have it, because a context is
a name on your machine. Slack, PagerDuty, Markdown and MCP name the cluster instead, if its
name holds no address or account. A record does not keep the context either.
`replay` names the cluster only when you set a `cluster_id`.

KubeTective never uses another cluster instead. Inside a pod it uses the cluster of the
pod only if nobody named a context and there is no kubeconfig.

`kubetective action <id>` names the cluster it would change. `--apply` compares it with
the cluster of the incident and refuses if they differ. It compares two things:

- the address of the API server, or the `cluster_id` that you set yourself
- the UID of the namespace `kube-system`, which every cluster has its own of. Two clusters
  behind the same address, such as `https://127.0.0.1:6443`, differ in it.

The UID is missing in records of older versions, and when your account may not read that
namespace. Then only the first point is compared. You see a note if that is not enough: the
record has no cluster id, you set the `cluster_id` yourself, the address is a local one, or
the kubeconfig sets a `tls-server-name` or a `proxy-url`.

The UID is kept only in the record on your machine. `sanitize` and `report` replace it, and
the REST API and MCP do not return it. Set `cluster_id` per cluster under `clusters:`. At
the top level all clusters share it.

## Settings file

`kubetective.yaml` in the state directory (`~/.kubetective/kubetective.yaml`) sets
defaults for an investigation. Example:

```yaml
# ~/.kubetective/kubetective.yaml
context: prod-eu
namespace: payments
since: 30m
kubeconfig: ~/.kube/config
prometheus_url: http://localhost:9090
loki_url: http://localhost:3100
git_repo: ~/code/payments-manifests
rules: ~/code/kubetective-rules # your own rules, a file or a directory, see rules.md
# owner_keys: [owner, team, contact] # labels and annotations that name an owner, this is the default. [none] switches it off.
#                                    Setting it also shows the text in chats, pull requests and MCP
# certificate_percent: 10 # for the risks of a scan: a certificate that is not renewed is urgent when less than this part of its life is left (1 to 90)
# cluster_id: prod-eu # optional: a name for the only cluster you use, shown in answers to alerts. With several, set it below
# webhook_url: https://ops.example.com/kubetective-hook   # opt-in completion notification
# webhook_secret: s3cret                                # HMAC key for the notification signature
# alerts:                          # answer alerts, see docs/alerts.md
#   slack_channel: C0123456789
#   pagerduty_from: oncall@example.com
#   base_url: https://kubetective.example.com # web console, for links in answers
#   # token, slack_signing_secret, slack_token and pagerduty_token work here
#   # too. Prefer the environment variables for them.
# scan:                            # custom resources in a scan, see below
#   grace: 10m
llm:
  provider: openai      # or ollama, vllm, llama.cpp
  model: gpt-4o-mini
  base_url: https://api.openai.com/v1
  api_key: sk-...       # or rely on KUBETECTIVE_LLM_API_KEY

# Per-context overrides: the key is the name of the context. When that context
# is the chosen one, the profile merges onto the top-level defaults field by
# field. Everything above is the fallback for any other context.
clusters:
  staging:
    namespace: staging
    loki_url: http://staging-loki:3100
  drone-eu:
    context: drone-eu
    kubeconfig: ~/.kube/corp
    namespace: drone
    cluster_id: drone-eu
```

### Custom resources in a scan

A scan reports [custom resources](guide.md#custom-resources) whose conditions say that they are
not ready. This is how to change what counts:

```yaml
scan:
  grace: 15m # how long an object may be not ready or report an error, 10m and 3m by default
  conditions:
    ContinuousArchiving: "False" # one more type, for every kind
    Synced: ignore               # never look at this type
    Bucket/Ready: ignore         # only for the kind Bucket
  ignore_kinds: # these are not read at all
    - backups.velero.io
    - "*.example.com"
```

- `conditions` adds to the default list. The value is the status that is a problem: `"True"`,
  `"False"` or `ignore`. An entry for one kind wins over one for every kind.
- For an operator that writes only a phase, use the name of the field: `phase: ignore`, or
  `Broker/phase: ignore` for one kind. `state`, `status`, `health` and `PostgresClusterStatus` work too.
- `ignore_kinds` has names as `kubectl api-resources` shows them, plural and group. `*` stands for
  any part.
- A profile under `clusters` can have its own `scan`. Its `conditions` are added to the ones at
  the top. Its `ignore_kinds` replace them.
- `scan`, `serve` and `mcp` use these settings. A value that means nothing stops them with an
  error.

Precedence is CLI flag > environment variable > per-context profile
> top-level `kubetective.yaml` > default.

| Environment variable | Purpose |
|---|---|
| `KUBETECTIVE_PROMETHEUS` | Prometheus base URL for metric evidence, such as memory, CPU and [how full a volume was](guide.md#disk-full) (same as `--prometheus-url`) |
| `KUBETECTIVE_LOKI_URL` | Grafana Loki base URL for log evidence (same as `--loki-url`) |
| `KUBETECTIVE_GIT_REPO` | Path to the manifests git checkout (same as `--git-repo`) |
| `KUBETECTIVE_RULES` | File or directory with [your own rules](rules.md) (same as `--rules`) |
| `KUBETECTIVE_OWNER_KEYS` | Labels and annotations that [name an owner](guide.md#the-name-of-the-owner), separated by commas (default `owner,team,contact`, `none` switches it off). Setting it also shows the text in [chats, pull requests and MCP answers](guide.md#the-name-of-the-owner) |
| `KUBETECTIVE_CERTIFICATE_PERCENT` | A [certificate that is not renewed](guide.md#risks) is urgent when less than this part of its life is left (default 10, from 1 to 90) |
| `KUBETECTIVE_CONTEXT` | kubeconfig context to target (same as `--context`, see [which cluster is used](#which-cluster-is-used)) |
| `KUBETECTIVE_CLUSTER_ID` | Override the incident-memory cluster id (default: sha256 of the API server host). Answers to alerts [show it](alerts.md#what-the-answer-says) as you wrote it |
| `KUBETECTIVE_LLM_MODEL` | LLM model name for the explainer |
| `KUBETECTIVE_LLM_BASE_URL` | OpenAI-compatible API base URL (default `https://api.openai.com/v1`) |
| `KUBETECTIVE_LLM_API_KEY` | API key (local servers like Ollama don't need one) |
| `KUBETECTIVE_WEBHOOK_URL` | POST a signed completion notification after every investigation (opt-in) |
| `KUBETECTIVE_WEBHOOK_SECRET` | Shared HMAC secret; the webhook body is signed with it (verify on the receiver side) |
| `KUBETECTIVE_SERVER_TOKEN` | Token that `serve` asks for on every request (see [login](api.md#login-and-limits)) |
| `KUBETECTIVE_ALERT_TOKEN` | Bearer token for `POST /v1/alerts/{provider}`. Without it the endpoint is off |
| `KUBETECTIVE_SLACK_SIGNING_SECRET` | Lets Slack slash commands reach that endpoint |
| `KUBETECTIVE_SLACK_TOKEN`, `KUBETECTIVE_SLACK_CHANNEL` | Bot token and channel id for answers in Slack threads, and for `scan --slack` and `changes --slack` |
| `KUBETECTIVE_PAGERDUTY_TOKEN`, `KUBETECTIVE_PAGERDUTY_FROM` | API key and user email for notes on PagerDuty incidents |
| `KUBETECTIVE_BASE_URL` | Address of the web console (`http` or `https`). Answers to alerts then [link to the incident](alerts.md#link-to-the-console) |
| `KUBETECTIVE_LOG_FORMAT` | Structured logs to stderr: `json` or `text` (off unless set; same as `--log-format`). `serve` always logs warnings, as text |
| `KUBETECTIVE_LOG_LEVEL` | Log level: `debug`, `info`, `warn` (default `info`) |
| `KUBETECTIVE_HOME` | State directory (default `~/.kubetective`: incidents, config) |
| `KUBETECTIVE_CONFIG` | Config file path (default `~/.kubetective/config.json`) |

Run `kubetective doctor` to check the whole wiring: engine version, config file,
calibration state, cluster connectivity,
[permissions](guide.md#with-access-to-one-namespace), incident store, and Prometheus/Loki
reachability. It exits non-zero if anything fails, so it works in CI.

The calibrated scoring temperature is persisted to `~/.kubetective/config.json` by
`benchmark --adopt` or `evaluate --adopt`, and loaded by every invocation. Without
`--adopt`, both commands only report the validated value.

## LLM explainer (optional)

The explainer rephrases the engine's verdict in plain language. It never
changes a score, invents a cause, or proposes an action — see
[architecture.md](architecture.md#safety-model) for the boundary.

```sh
# OpenAI, or any compatible endpoint: Ollama, vLLM, llama.cpp
export KUBETECTIVE_LLM_MODEL=gpt-4o-mini
export KUBETECTIVE_LLM_API_KEY=sk-...
kubetective investigate deployment/checkout --llm
```

Output gains an `AI SYNTHESIS (non-authoritative)` section carrying the
explanation, its uncertainty, follow-ups, and the model's own confidence — kept
visually and semantically separate from the engine's. An unreachable model
degrades quietly; the deterministic verdict always stands.

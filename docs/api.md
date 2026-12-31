# API reference

KubeTective exposes the same investigation pipeline three ways: the CLI, a REST
server, and an MCP server. There is exactly one engine — `api.Investigator` —
and all three are thin adapters over it, so a verdict is identical whichever
door you come through.

## REST

Full machine-readable spec: **[`openapi.yaml`](openapi.yaml)** (OpenAPI 3.1). A running
server has it as JSON under `/openapi.json`.

```sh
kubetective serve --listen :8080
```

Browse it locally with any OpenAPI viewer:

```sh
npx @redocly/cli preview-docs docs/openapi.yaml
# or
docker run -p 8081:8080 -e SWAGGER_JSON=/spec/openapi.yaml \
  -v "$PWD/docs:/spec" swaggerapi/swagger-ui
```

### Endpoints

| Method | Path | Description |
|---|---|---|
| `POST` | `/v1/investigate` | Run an investigation, return the full result |
| `GET` | `/v1/incidents` | List recorded incident ids, newest first |
| `GET` | `/v1/incidents?view=summary` | The newest 200 with status, severity and cause, analyzed by the running version |
| `GET` | `/v1/incidents/{id}` | Read a full incident record |
| `GET` | `/v1/incidents/{id}/report` | The record analyzed by the running version: timeline, graph, evidence with its facts, next steps |
| `POST` | `/v1/scan` | Rank everything that is broken right now. Body: `{"namespace": ""}`. See [what a scan covers](#what-a-scan-covers) |
| `POST` | `/v1/upgrade-check` | What a drain of the nodes runs into. Body: `{"node": "", "selector": "", "to": ""}`, all optional. See [the upgrade check](#the-upgrade-check) |
| `POST` | `/v1/changes` | List [what changed](guide.md#what-changed). Body: `{"namespace": "", "since": "3h", "around": "", "limit": 50, "page": ""}`, all optional. See [the list of changes](#the-list-of-changes) |
| `GET` | `/v1/server` | Version, cluster id, and whether a live cluster is connected |
| `POST` | `/v1/alerts/{provider}` | Investigate an alert and answer in its thread. Only with a token, see [alerts](alerts.md) |
| `GET` | `/openapi.json` | Description of this API |
| `GET` | `/healthz` | Liveness |
| `GET` | `/metrics` | Self-telemetry (expvar counters) |
| `GET` | `/`, `/scan`, `/upgrade`, `/changes`, `/incidents/{id}` | [Web console](#web-console) |

### What a scan covers

An empty `items` does not mean that everything is fine. These fields say what was looked at.
The `scan` tool of the MCP server returns the same.

| Field | Meaning |
|---|---|
| `namespace` | The namespace that was scanned. Missing when all were |
| `notice` | Set when all namespaces were asked for and only one could be read. A sentence for people |
| `unchecked` | Kinds that could not be read. The account of the server may not read them, or the API server gave an error. Each kind is there once |
| `not_covered` | Areas that no scan looks at. Always there |
| `too_early` | What began to fail or to start [a moment ago](guide.md#too-early-to-say). It has the fields of an item. Missing when there is nothing. While it is there, an empty `items` does not mean that nothing is broken |
| `restarted` | Workloads that [restarted](guide.md#restarted-once) and are ready since then. They have the fields of an item, and they are not broken. `status` is `RESTARTED`, `RECOVERED` for one that is ready for less than 10 minutes after several restarts, or `RECURRING` for one that restarts again and again. The last two have the severity `WARNING`. Missing when there are none. `restarted_skipped` counts the ones over the limit of five |
| `risks` | [Risks](guide.md#risks), apart from `items`. Always there, and empty when there are none |
| `groups` | What several broken workloads [have in common](guide.md#what-broken-workloads-have-in-common), with the numbers for both sides. An item names its group in `group` |
| `notes` | Sentences for people about what is no problem, such as suspended updates |
| `custom_resources` | How many kinds and objects of [custom resources](guide.md#custom-resources) were read. `not_allowed` lists the kinds that the account may not read, `limits` what stopped the reading early |

Each item has a `type`:

| `type` | What it is |
|---|---|
| `workload` | A broken workload |
| `update` | A [failed update](guide.md#failed-updates) of Flux or Argo CD. `affects` lists what waits for it |
| `custom-resource` | Custom resources of one kind with the same reason. `objects` has the kind, the condition, the reason, the count and up to five examples. `target` is the one that broke first |

`since` is when an update or a custom resource began to fail. `also_failing` lists updates and
custom resources that fail because of the item. They have no item of their own.

`other_fault` is the second fault of a workload that waits for a ConfigMap or Secret and is broken
without that too.

A risk has a `kind` (`webhook` or `certificate`), an `urgency` (`high`, `low` or `note`), the
`target`, a `text`, a `detail`, [who acts](#who-acts) in `who`, the `next` step and a `check` command. `webhook` is the name
inside of the webhook configuration. `blocks` counts the items of the same scan that the webhook
already stops. `same_as` is the item of the scan that is broken behind the webhook.

If not even one namespace can be read, the scan is an error that says what to do.

### The upgrade check

`POST /v1/upgrade-check` and `kubetective upgrade-check --format=json` give the same fields. The guide
explains [what it finds](guide.md#before-an-upgrade).

| Field | Meaning |
|---|---|
| `target` | `cluster`, `node/NAME` or `nodes with LABELS` |
| `server_version`, `to_version` | The version now, and the one that was checked for |
| `nodes`, `pods_moved` | The nodes that were checked, and how many pods a drain moves |
| `counts` | `blocks`, `hurts` and `notes` |
| `findings` | Worst first. Each has `kind`, `level`, `target`, `nodes`, `pods`, `text`, `who`, `next` and `check` |
| `unchecked` | What could not be read: `resource`, `reason` and what is `missing` because of it |
| `not_covered` | What this check never looks at |

`kind` is a stable name: `budget-never`, `budget-full`, `budget-broken`, `budget-cannot-count`,
`budget-not-counted`, `budget-twice`, `budget-runs-out`, `pod-does-not-end`, `node-not-ready`, `no-controller`, `host-path`,
`host-path-read`, `local-volume`, `no-other-node`, `not-enough-room`, `only-node`, `long-termination`,
`webhook-down`, `webhook-one-node`, `volume-stuck`, `volumes-move`, `kubelet-too-old`, `node-cordoned`,
`single-replica`, `all-on-one-node`, `no-budget`, `empty-dir`, `pod-finalizer`, `deprecated-api` and `deprecated-api-hint`.

A node that does not exist or a selector that is not valid is a 400.

### The list of changes

The MCP tool `changes` returns the same.

| Field | Meaning |
|---|---|
| `from`, `to`, `order` | The window, and `newest-first` or `oldest-first`. The second one is for `around` |
| `changes` | One page. Each has `at`, `kind`, `object`, `text`, `source`, and maybe `by` and `hint`. `by` has the names of known tools only, because a field manager can have the name of a person |
| `kind` | `rollout`, `sync`, `scale`, `node`, `workload`, `policy` or `crd` |
| `source` | Where the time comes from: `creation-time`, `event`, `status` or `managed-fields` |
| `hint` | True when the time or the kind of change is not certain |
| `total`, `offset`, `next` | How many there are, where this page starts, and the value of `page` for the next one |
| `undated` | Rollbacks, and events that Kubernetes combined, which can be in the window, but whose time is not known. Each has `object`, `text`, and maybe the limits `after` and `before`. They are not in `changes` and not in `total` |
| `not_visible` | What no list can show. Always there |
| `unchecked`, `limits`, `notice` | Kinds that could not be read, kinds with too many objects, and a sentence when only one namespace was read |

### Login and limits

```sh
export KUBETECTIVE_SERVER_TOKEN=$(openssl rand -hex 32)
kubetective serve
curl -H "Authorization: Bearer $KUBETECTIVE_SERVER_TOKEN" localhost:8080/v1/incidents
```

With a token, every request needs it. The answer is 401 otherwise. Only
`/healthz`, `/openapi.json` and the files of the console are open, because they
contain no data. `/v1/alerts` has a [token of its own](alerts.md). The console
asks for the token and keeps it until the tab closes.

`--auth-token` does the same, but other users of the machine can see it in the process
list. The server does not speak TLS. Put something in front of it that does, or the token
crosses the network in plain text.

**Without a token there is no login.** That is the default, for use on your own machine.
`serve` prints a warning when it then listens on an address that others can
reach. `--no-auth` says that you mean it.

One address can start 60 investigations, scans and lists of changes per minute. More get a 429 with
`Retry-After`. `--rate-limit` changes the number, and 0 turns it off. Wrong tokens
have a limit of their own. Behind a proxy all users have the address of the proxy and share
the limits. An empty token stops the server at the start, so a variable that was not filled in
does not open it.

### Web console

![The console: an incident list, the timeline and ranked causes, and the raw fact behind the selected evidence](console.png)

Open the server's address in a browser. To look around without a cluster:

```sh
kubetective serve --demo
```

Every piece of evidence has a number. `1.3` is the third line of the first
explanation. The same number marks it in the score, on the timeline, and in the
table of facts. Select it and the panel on the right shows the facts behind it, as they were
read, with the query that read them. A link such as `/incidents/<id>#1.3` opens
the incident on that evidence.

Warm colors mean broken and blue means changed. `Ctrl K` finds an incident or
investigates a target, `J` and `K` move through incidents, `N` and `P` through
the evidence, and `?` lists the shortcuts.

The console is part of the binary and loads nothing from other hosts. It can start
an investigation, a scan, an [upgrade check](guide.md#before-an-upgrade) or a list of [changes](guide.md#what-changed), which only read. It cannot change the cluster: it
shows the dry-run command and you run it. Set a [token](#login-and-limits) when
others can reach it. Requests that another
website starts in your browser are refused.

### Example

```sh
curl -sS localhost:8080/v1/investigate \
  -H 'content-type: application/json' \
  -d '{"target":"deployment/checkout","namespace":"prod","since_minutes":30}' \
| jq '{
    status:     .incident.status,
    confidence: .incident.confidence,
    cause:      .hypotheses[0].claim,
    evidence:   [.hypotheses[0].score.lines[] | "\(.label) (\(.delta))"],
    replay:     .meta.record_id
  }'
```

```json
{
  "status": "OOMKILLED",
  "confidence": 0.97,
  "cause": "Configuration regression: commit 9f2c1a7d (checkout: bump CACHE_SIZE 5000 -> 50000) preceded the failure",
  "evidence": [
    "commit 9f2c1a7d: checkout: bump CACHE_SIZE 5000 -> 50000 (30)",
    "commit 6 min before onset (25)",
    "workload observed changed in window (10)",
    "mechanism: failure follows the change (30)"
  ],
  "replay": "incident-1754575200-checkout"
}
```

Negative `delta` values are contradicting evidence — the engine records what
argues *against* its own conclusion, not only what supports it.

`who` and `check` answer the next two questions:

```sh
kubetective demo config --format=json | jq '{who, next: .recommendations[0].action, check}'
```

```json
{
  "who": {
    "side": "workload",
    "reason": "The ConfigMap key LOG_LEVEL is missing in pay-config.",
    "not_visible": [
      "nodes",
      "control plane"
    ]
  },
  "next": "add LOG_LEVEL to ConfigMap pay-config",
  "check": "kubectl rollout status deployment/pay -n prod"
}
```

The same `who` is on every item of `/v1/scan` and on every row of `/v1/incidents`. `unclear` is an
answer. Do not send it to a team.

### Things worth knowing

- **The login is optional.** Without a [token](#login-and-limits), keep the server on localhost or
  behind something that checks who is asking.
- **Read-only.** There is no remediation endpoint. Applying an action stays
  human-gated in the CLI behind an explicit `--yes`.
- **Every investigation is recorded.** A successful `POST /v1/investigate`
  appends a JSONL record and returns its id in `meta.record_id`. Replay it with
  `kubetective replay <id>` and you get the same verdict.
- Request bodies are capped at 1 MiB.

## MCP

```sh
kubetective mcp   # JSON-RPC 2.0 over stdio
```

Tools: `investigate`, `scan`, `upgrade_check`, `changes`, `replay`, `list_incidents`, `read_incident`,
`action_preview`. All read-only.

`investigate` returns a short answer since v1.7.0: `target`, `status`, `severity`, `cause`,
`confidence`, up to 5 `facts`, `hint`, `who`, `next`, `check`, `cluster` and `not_checked`. The
commands do not name the cluster, so `cluster` does. `hint` names a deploy shortly before the
failure that nothing proves to be the cause. It can also be a change that Flux or Argo CD could
not apply. `note` says why there is no cause, for example that the workload has 0 replicas.
`record_id` is there when the result was recorded. Up to v1.6 it returned the
[whole result](#the-result-shape). Ask for that with `detail`:

```json
{ "target": "deployment/checkout", "namespace": "prod", "detail": "full" }
```

`replay` always returns the whole result.

`upgrade_check` returns the fields of [the upgrade check](#the-upgrade-check) with two differences.
`findings` has only what blocks or hurts, with up to 5 names each. `notes` has one sentence for each
kind of note.

The answers go to a model provider. So no tool returns the
[name of an owner](guide.md#the-name-of-the-owner) unless you set `owner_keys` or
`KUBETECTIVE_OWNER_KEYS`.

A rollback in `action_preview` names its revision in `args`. It has a `warning` when that
revision is not known to work, or when Flux or Argo CD can undo the rollback. `check` is the
command that shows whether it worked. `no_rollback` says why none is offered.

There is deliberately no apply tool. An agent can investigate, read history, and
see what a remediation *would* do; executing it requires a human at a terminal.

Wire it into an MCP client (Claude Code, Cursor, …):

```json
{
  "mcpServers": {
    "kubetective": { "command": "kubetective", "args": ["mcp"] }
  }
}
```

## The result shape

Every adapter returns the same `InvestigationResult`. The CLI renders a narrow
slice of it — "collect more than you show" — while `--format=json` and the REST
API return all of it:

| Field | What it holds |
|---|---|
| `incident` | The header card: status, severity, confidence |
| `hypotheses` | Ranked candidate causes, each with a full score breakdown |
| `findings` | Deterministic analyzer outputs, evidence-anchored |
| `evidence` | Claims tied to observations, with weight and strength |
| `observations` | Every normalized fact collected |
| `timeline` | Observations anchored to incident onset |
| `graph` | Resource relationships (owns, runs-on, selects) |
| `changes` | The "what changed?" ranking |
| `who` | [Who has to act](guide.md#who-acts): `side` (`workload`, `cluster-setup`, `platform`, `unclear`), `reason`, `not_visible`, and if known `resource` (another service) and `owner`. Missing when nothing is wrong |
| `check` | A read-only command that shows whether a fix worked |
| `recommendations` | Typed actions from a rule table, with risk |
| `dependents` | The blast radius: workloads that call the target |
| `seen_before` | Earlier incidents with the same cause, and what fixed them |
| `evidence_gaps` | What was expected and missing — never silent |
| `alert` | The alert that started it: `name` and `provider`. Only from `kubetective alert`, and not for a Slack command |
| `alert_group` | One answer for a notification with alerts about [several targets](alerts.md#many-alerts-one-answer): `causes` with `explains` and `possible`, and `not_explained` with a reason for each alert. The rest of the result is about the first target. Only from `kubetective alert` |
| `meta` | Engine version, duration, sources configured and hit, record id, and the cluster name: your `cluster_id`, or else the context (`kubetective investigate` and `alert`) |

Schemas for all of them are in [`openapi.yaml`](openapi.yaml).

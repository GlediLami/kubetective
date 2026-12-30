# How it works

```
kubectl investigate deployment/checkout
        │
        ▼
┌─────────────┐   ┌────────────────┐   ┌──────────────────┐
│  Collect    │──▶│  Build         │──▶│  Analyze         │
│  (k8s, prom,│   │  timeline,     │   │  (36 rule-based  │
│  git, gitops│   │  evidence      │   │  analyzers)      │
│  (staged)   │   │  graph, changes│   │                  │
└─────────────┘   └────────────────┘   └────────┬─────────┘
                                                ▼
┌─────────────────┐   ┌──────────────────────────────────────┐
│  Record +       │◀──│  Score (weighted evidence -> margin → │
│  replay JSONL   │   │  calibrated confidence) + hypothesis  │
│  ~/.kubetective/│   │  engine (merge, rerank, outrank)      │
└─────────────────┘   └──────────────────────────────────────┘
```

1. **Collect.** Observations are normalized facts (`pod.state`, `container.waiting`,
   `event.recorded`, `git.commit`, ...). Nothing raw (log lines, secrets,
   annotations) crosses this boundary.
   A read that fails is a fact too (`read.failed`), so the report and a replay both show
   it as an evidence gap. Everything the collectors read is on one list, `Reads` in
   `internal/collect/kubernetes/access.go`. `doctor` checks that list, and a test compares
   it with `deploy/rbac.yaml` and `deploy/rbac-namespace.yaml`.
   A scan also reads webhook configurations and Certificates. What it finds there is a risk
   (`internal/scan/risks.go`), not a broken workload.
   The GitOps collector runs after the Kubernetes collector and uses its owner chain. It
   keeps a Flux or Argo CD object only with evidence that the object manages the target.
   The record says which evidence (`match`) and which workloads. The rules are in
   `internal/collect/gitops/match.go` and in the [guide](guide.md#flux-and-argo-cd).
   When the target is an update itself, such as a HelmRelease, the same collector reads its
   state into one fact (`gitops.update`), and the Kubernetes collector stays quiet.
2. **Build.** The timeline anchors every observation in time. The evidence graph
   links resources (owns, runs-on, changed-before). The change detector answers
   "what changed?".
   A commit is compared with its parent. The record keeps the setting and, for
   limits, images, replicas, ports and probe timings, the old and new value. Env
   values, commands and other values are never kept, only their names.
3. **Analyze.** Each analyzer activates on its observations and emits evidence with
   explicit weights (e.g. `+30` for a CrashLoopBackOff state).
   An event is history. Before the analyzers run, `internal/analyze/current.go` takes out
   the events of a pod whose trouble is over, such as `FailedScheduling` for a pod that
   runs. The present state decides: phase, node, ready, restarts and the age of the pod.
   An event counts when the record has no state for its pod. The timeline shows all events.
4. **Score.** Margin = Σ weight·strength − gap penalties. Confidence = sigmoid
   (margin / T). T is fitted against the scenario suite by minimising negative
   log-likelihood and leave-one-out validated, but adopted only if the fit
   clears four conditions: the suite contains incorrect predictions, the fit is
   not pinned to the edge of the search grid, and it beats the default
   out-of-sample on **both** NLL and Brier by at least 2%. Two proper scoring
   rules rather than expected calibration error, because ECE is binned and its
   leave-one-out estimate moved by twenty points when a single scenario was
   added — see `internal/score/calibrate.go`. ECE is reported, not gated on.
   Every score carries its line-by-line breakdown.

   The benchmark itself always grades at the *default* temperature, never the
   adopted one. It is the instrument that produces the calibration, so grading
   it at its own output closes a loop — the first adopted fit rescaled every
   score and failed 14 of 25 scenarios against thresholds written at the old
   scale.
5. **Who acts and what next.** `internal/who` reads the finished result: the top cause, the facts
   it cites, the causes close behind it and the refused reads. One table holds a side for every
   category, with the reason, and a test fails when a category has no entry. The default is
   unclear. `internal/recommend` then names the next step and a read-only command to check it.
   The owner text leaves the machine only when the user named the keys. `Who.Shared` does that for
   chats, markdown and MCP. Nothing of this is recorded, so a replay of an older record has it too.
6. **Record.** The full investigation is appended to the incident store.

A scan sits on top. `internal/scan` lists pods, objects without pods, updates
(`internal/collect/gitops/updates.go`) and custom resources (`custom.go`), and folds together
what has one cause. Then it runs steps 1 to 5 for each workload and update that is left. Custom
resources are only listed. The kinds come from the discovery of the API server, which is two
calls. One question for the rights of the account saves a request for every kind that would be
refused. The investigations of one scan share the lists that several parts need, such as events,
namespaces and applications (`collect.ShareLists`). Which condition is a problem is in `conditions.go`, with the project each type comes
from.

Then `groups.go` looks for what the broken workloads share. There are two ways. The verdicts of
several workloads name the same object (`internal/together`). Or the pods that are broken share a
node, a zone, a node pool, a storage class or a deploy that the healthy ones do not have. The
second one is a comparison: `broken()` keeps a few facts of every pod, and an exact test of Fisher
over workloads decides if chance explains the difference. It reads nodes and volume claims only
when enough workloads are broken. A comparison never names a cause.

`upgrade-check` is apart from the pipeline (`internal/upgrade`). It reads the cluster once and
compares pods, nodes, volumes and budgets with plain rules. It has no score, because it says what
the objects allow and not why something broke. It shares the comparison of a pod with a node with
the investigation (`internal/collect/kubernetes/drain.go`), and it writes no record.

The adoption gate and the causality discipline (no `CAUSED_BY` claims without
mechanism, direction, and exclusivity) keep the output honest by construction.

`internal/changes` lists what changed in a time window. It compares ReplicaSets and ControllerRevisions with
the same `manifest.TemplateDiff` as an investigation, and reads events, creation times and `managedFields`. It
keeps no history of its own and reaches no verdict. A rollback uses an old version object again, so its
creation time says nothing. Without an event or a write that dates it, it goes to `undated` and not to the
timeline. The
ReplicaSet in a scale event is not the Deployment, so `scaling.go` first decides whether a rollout was going on.
Events are read before the objects, so an object that was made in between is not called deleted. The
cursor of a page holds the window, so the pages belong together.

An alert notification can name many targets. `internal/alertgroup` investigates up to ten of them,
one after the other, and compares the verdicts with the same `internal/together` as a scan. Whether an
alert is explained is decided by `report.Explains`, which knows the alerts of kube-prometheus. The
queue, the limits and the memory of alerts are in `internal/server/alerts.go`. The memory of causes that
were answered is in `internal/cli/alert_answer.go`. What a channel was told about each workload is in
`internal/cli/alert_heard.go`, and only a message that arrived counts. Both are lost with a restart, and then an answer
comes twice and not never.

## Safety model

- **Read-only by default.** Investigation never mutates the cluster.
- **Remediation is gated.** `kubetective action <incident-id>` only previews
  (`kubectl rollout undo ... --dry-run=client` equivalents). Applying requires
  `--apply <id> --yes`, an explicit human approval, and appends an audit record
  with user, timestamp, evidence, risk, and result to the incident file.
- **ConfigMaps are read, not recorded.** Only the ones a pod uses, to find the
  services named in them. Secrets are never read.
- **LLM is optional and constrained.** The model receives only a digest
  (no log lines, no kubeconfig). An analyzer that quotes the log marks the quote, and the digest
  and `scan --slack` leave it out. Other quoted cluster messages are filtered first. Its output is validated strict JSON,
  and it cannot change scores or propose actions. Unreachable models degrade
  gracefully; the deterministic verdict always stands.
- **No secrets leave the machine.** The digest boundary is regression-tested.

## Development

```sh
make build test vet fmt tidy
make scenarios                 # alias for: kubetective benchmark
kubetective evaluate           # full markdown report, CI-friendly
```

- Go 1.27 or newer, no other build-time dependencies.
- Unit tests cover every package. Collectors use fake clientsets; scoring,
  calibration, redaction, timeline, graph, actions, REST and MCP protocols have
  dedicated suites.
- **Container smoke:** `hack/smoke-container.sh` builds the distroless image and
  runs `doctor`, a live investigation, and the remediation E2E in a throwaway
  kind cluster under `deploy/rbac.yaml` and `deploy/rbac-actions.yaml`. Needs docker, kind and kubectl on
  `PATH`. CI runs it on every push.
- Adding an analyzer: implement `analyze.Analyzer` (see `internal/analyze/` for
  worked examples), register it in `internal/cli/root.go`, and ship a scenario
  proving it. `kubetective benchmark` must stay green.

# How it works

```
kubectl investigate deployment/checkout
        │
        ▼
┌─────────────┐   ┌────────────────┐   ┌──────────────────┐
│  Collect    │──▶│  Build         │──▶│  Analyze         │
│  (k8s, prom,│   │  timeline,     │   │  (33 rule-based  │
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
   it with `deploy/rbac.yaml`.
   The GitOps collector runs after the Kubernetes collector and uses its owner chain. It
   keeps a Flux or Argo CD object only with evidence that the object manages the target.
   The record says which evidence (`match`) and which workloads. The rules are in
   `internal/collect/gitops/match.go` and in the [guide](guide.md#flux-and-argo-cd).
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
5. **Record.** The full investigation is appended to the incident store.

The adoption gate and the causality discipline (no `CAUSED_BY` claims without
mechanism, direction, and exclusivity) keep the output honest by construction.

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
  kind cluster under `deploy/rbac.yaml`. Needs docker, kind and kubectl on
  `PATH`. CI runs it on every push.
- Adding an analyzer: implement `analyze.Analyzer` (see `internal/analyze/` for
  worked examples), register it in `internal/cli/root.go`, and ship a scenario
  proving it. `kubetective benchmark` must stay green.

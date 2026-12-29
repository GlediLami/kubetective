# KubeTective

[![ci](https://github.com/GlediLami/kubetective/actions/workflows/ci.yml/badge.svg)](https://github.com/GlediLami/kubetective/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/GlediLami/kubetective?sort=semver)](https://github.com/GlediLami/kubetective/releases/latest)
[![license](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

KubeTective investigates Kubernetes incidents. It collects facts from the
cluster, builds a timeline, ranks possible causes and prints the evidence
behind each score. The verdict comes from rules, not from a language model, so
the same recording always gives the same result.

[Docs](https://gledilami.github.io/kubetective/) ·
[Changelog](CHANGELOG.md) ·
[Contributing](CONTRIBUTING.md)

![demo](demo.gif)

Kubernetes reports the symptom (`OOMKilled`). KubeTective links it to the
commit that came six minutes before. Each line under EVIDENCE adds to the
score, and the numbers in brackets show how much.

## Try it without a cluster

```sh
brew install gledilami/kubetective/kubetective
kubetective demo             # an OOM kill and the commit behind it
kubetective demo upstream    # a frontend that fails because of a database
```

Or look around in the web console:

```sh
kubetective serve --demo     # then open http://127.0.0.1:8080
```

![The web console: incident list, timeline, ranked causes, and the raw fact behind the selected evidence](docs/console.png)

Every piece of evidence has a number. Select it and the console shows the raw facts
behind it, and marks them on the timeline and the resource map.
[More about the console](docs/api.md#web-console).

The demo runs the real engine over an incident that ships inside the binary. It
needs no cluster and writes nothing. More recordings are in
[`scenarios/`](scenarios/), and `kubetective replay` runs them.

## Install

```sh
brew install gledilami/kubetective/kubetective
go install github.com/GlediLami/kubetective/cmd/kubetective@latest
```

The Homebrew formula lives in the tap repository
[GlediLami/homebrew-kubetective](https://github.com/GlediLami/homebrew-kubetective).
Each release updates it, so `brew upgrade kubetective` gets the new version.

To use it as a `kubectl` plugin, put the `kubectl-investigate` binary on your
`PATH`:

```sh
make install-plugin
kubectl investigate deployment/checkout -n prod --since=30m
```

Building from source needs Go 1.26 or newer.

## Usage

```sh
kubetective investigate deployment/checkout -n prod --since=30m
kubetective investigate pod/checkout-7f84c9 -n prod
kubetective investigate service/checkout -n prod
kubetective investigate cronjob/backup -n prod
kubetective scan                       # rank everything that is broken
kubetective incidents                  # list recorded investigations
kubetective replay <incident-id>       # run one again
kubetective incidents resolve <incident-id> "rolled back 9f2c1a7"
kubetective action <incident-id>       # preview a fix (read-only)
kubetective doctor                     # check kubeconfig, store and sources
```

Supported targets are `pod`, `deployment`, `statefulset`, `daemonset`, `job`,
`cronjob`, `service` and `namespace`.

`--format=markdown` prints a report for a pull request or a postmortem.
`--format=json` prints everything.

### Exit codes for scripts

`--exit-code` works with `investigate`, `replay` and `alert`.

| Code | Meaning |
|---|---|
| 0 | No incident, or one below the threshold |
| 1 | Wrong usage |
| 2 | The verdict has at least the given severity (default `high`, or for example `--exit-code=critical`) |
| 3 | No verdict: the cluster or the target could not be read |

A failure without a known cause counts as `high`.

### Seen before

When the same workload fails for the same reason again, the report says so and
shows what fixed it last time. The fix comes from `kubetective incidents
resolve`, or from an action applied with `kubetective action --apply`.

### In CI and in alerts

- The [GitHub Action](docs/github-action.md) waits for a rollout. When it fails,
  it comments the cause and the commit on the pull request.
- [Alert integrations](docs/alerts.md) take Alertmanager, Grafana, PagerDuty and
  Slack webhooks and answer in the alert's thread.

### On a schedule

`kubetective scan --state seen.json --slack` posts only the problems that an
earlier scan did not report. [scheduled-scan.yaml](deploy/scheduled-scan.yaml) runs
it every ten minutes in the cluster.

More evidence sources are optional. If a source is missing, the report lists
it under EVIDENCE GAPS.

```sh
kubetective investigate deployment/checkout -n prod \
  --prometheus-url http://localhost:9090 \
  --loki-url http://localhost:3100 \
  --git-repo ~/code/manifests
```

`--git-repo` is what links a failure to a commit. The commit is read, not only its
date: a memory limit that went from `1Gi` to `256Mi` right before an OOM kill counts for
the commit, and a commit that changed only a comment is not blamed. Manifests, Kustomize
files and Helm values work, Helm templates do not. Without `--git-repo`, the report still
lists what the last rollout of a Deployment changed: images, limits, probes and the
names of env variables, never their values.

## What it detects

There are 27 analyzers:

- **Crashes:** OOM kills, crash loops, containers that cannot start, liveness and
  readiness probes, CPU throttling, failed Jobs and CronJobs.
- **Pods that do not start:** image pulls, missing Secrets and ConfigMaps, blocked
  init containers, scheduling, PVC binding, volumes that cannot be attached,
  network setup (CNI), and pods refused by a quota, a policy or a webhook.
- **Nodes:** pressure, evictions, and nodes that stopped answering.
- **Services:** selectors and ports that match nothing, load balancers without an
  address, broken upstream services, HPA limits and DNS.
- **Traffic from outside:** an Ingress, HTTPRoute or Gateway that points at a missing
  service, port or class, or that no controller accepts, and cert-manager certificates
  that expired or were never issued.
- **Network policies:** a policy that blocks a call between two services, or DNS.
- **Changes:** a configuration regression linked to a Git or GitOps commit.
- **Deletions:** pods and namespaces stuck in Terminating.

A workload that fails because of another one is reported that way. The engine
finds the services a pod calls in its probes, init containers, env values,
arguments and ConfigMaps, and follows them two steps. It keeps the name of the service,
never the value. The report also lists who calls the broken workload.

[Your own rules](docs/rules.md) in YAML add causes that only exist in your clusters.

If nothing matches, the verdict is "Unknown" and the report lists what is
visibly broken.

Evidence comes from Kubernetes, Prometheus, Loki, Git, Flux and Argo CD.

KubeTective runs as a CLI, a `kubectl` plugin, a web console with a REST API (`serve`) or an MCP
server (`mcp`). Every investigation is saved as a JSONL record under
`~/.kubetective/incidents`, so it can be replayed or turned into a test case.

## How the score works

Each analyzer adds evidence terms with fixed weights. The score is their sum on
a [six-band scale](internal/score/scale.go), and every term is printed. An
optional LLM can rewrite the explanation in plainer words. It cannot change the
score, the cause or the action.

Remediation is read-only by default. `kubetective action <incident-id>` shows
the change. It runs only with `--apply <action-id> --yes`.

## Use it from an AI agent

`kubetective mcp` is a local MCP server over stdio. Its tools (`investigate`,
`scan`, `replay`, `list_incidents`, `read_incident`, `action_preview`) are read-only.

```sh
claude mcp add kubetective -- kubetective mcp
```

[![KubeTective MCP server](https://glama.ai/mcp/servers/GlediLami/kubetective/badges/score.svg)](https://glama.ai/mcp/servers/GlediLami/kubetective)

The [agent skill](skills/kubernetes-incident-investigation/SKILL.md) tells a
coding agent when to use KubeTective and how to report its findings without
inventing causes. Copy the folder into `~/.claude/skills/` (Claude Code) or
your agent's skills directory. For assistants that read docs,
[llms.txt](https://gledilami.github.io/kubetective/llms.txt) is a short index
and [llms-full.txt](https://gledilami.github.io/kubetective/llms-full.txt) has
everything in one file.

## Benchmark

The scenario suite runs on every commit:

```
61/65 scenarios passed (4 hard scenarios are advisory: they calibrate, they do not gate)
mutation gate: 44/44 causal claims held (the verdict changes when its evidence is removed)
noise gate:    65/65 verdicts held under 500 irrelevant observations
calibration:   63 ground-truth points (3 incorrect), accuracy 95%
```

32 scenarios were recorded on a real cluster, with faults put there on purpose. The
analyzers were written with the scenarios in view, so the 95% says that known bugs are
fixed. It is not a measure of new incidents. For that there is one number: version 1.3 ran
on 23 of the recordings before anybody wrote a rule for them, and got 18 right (78%). The
[scenario notes](scenarios/README.md) list every case and its limits.

`kubetective benchmark --adopt` writes the fitted calibration to
`~/.kubetective/config.json`. After that, displayed confidence values change
(for example 97% becomes 85% in the example above). Without `--adopt` the
config is not touched.

## Known limits

- The score is not a probability measured on real clusters. It adds up fixed
  weights.
- A Service that sends traffic to a port number no container declares is only
  listed as a hint, because declaring a port is optional.
- A commit is linked by time and by what it changed. That is strong evidence, not proof.
  The report shows both, and you decide.
- A NetworkPolicy is read, not tested. Some network plugins do not enforce policies.
- The expiry of a TLS certificate is known only when cert-manager manages it. Secrets are
  never read.
- Without Prometheus, CPU throttling is inferred from a very small CPU limit and
  probe timeouts. The score stays below 80% then.
- Dependencies are found by the name of a Service in the same namespace. A
  service named only in a Secret or in application code is not seen.
- `namespace/...` reports only the strongest problem in the namespace. Use
  `kubetective scan -n <namespace>` to see all of them.

## Documentation

| | |
|---|---|
| [CLI reference](docs/cli.md) | Every command and flag |
| [Configuration](docs/configuration.md) | Config file, env vars, per-context profiles |
| [Your own rules](docs/rules.md) | Add causes in YAML |
| [API reference](docs/api.md) · [OpenAPI spec](docs/openapi.yaml) | REST and MCP servers |
| [Architecture](docs/architecture.md) | Pipeline and safety model |
| [Alert integrations](docs/alerts.md) | Alertmanager, Grafana, PagerDuty and Slack webhooks, replies in the thread |
| [GitHub Action](docs/github-action.md) | Deploy gate with a pull request comment |
| [Benchmark suite](scenarios/README.md) | What the gates measure |
| [Releasing](RELEASING.md) | Release runbook, Homebrew tap, MCP Registry |
| [AI discoverability](docs/ai-discoverability.md) | llms.txt, listings, monthly assistant benchmark |

## Contributing

The most useful contribution is a real incident.
`kubetective scenario new <incident-id>` sanitises a recording, replays it and
drafts a scenario for you to correct. A scenario the engine gets wrong is as
useful as one it gets right.

```sh
make build test vet fmt
bin/kubetective benchmark
```

A new analyzer implements `analyze.Analyzer`, is registered in
`internal/cli/root.go`, and comes with a scenario. See
[CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE)

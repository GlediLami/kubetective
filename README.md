# KubeTective

[![ci](https://github.com/GlediLami/kubetective/actions/workflows/ci.yml/badge.svg)](https://github.com/GlediLami/kubetective/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/GlediLami/kubetective?sort=semver)](https://github.com/GlediLami/kubetective/releases/latest)
[![license](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

**Find out why a Kubernetes workload broke, and which change did it.** Every cause has a
score, and every point of the score leads to a fact from your cluster. Rules decide, not a
language model.

[Docs](https://gledilami.github.io/kubetective/) · [Guide](docs/guide.md) · [CLI](docs/cli.md) · [Changelog](CHANGELOG.md)

![The web console: a commit lowered the memory limit, and the container was killed](demo.gif)

## Try it

```sh
brew install gledilami/kubetective/kubetective

kubetective demo             # a real incident, no cluster needed
kubetective serve --demo     # the console from the picture, on http://127.0.0.1:8080
```

## Use it on your cluster

```sh
kubetective scan                                       # rank everything that is broken
kubetective changes                                    # list what changed in the last hours
kubetective investigate deployment/checkout -n prod    # find the cause of one failure
kubetective investigate deployment/checkout -n prod --git-repo ~/code/manifests
```

```
$ kubetective demo config
deployment/prod/pay: MISSINGCONFIG, high, 87%

CAUSE: Missing key "LOG_LEVEL" in ConfigMap "pay-config": the pod references it
  and cannot start without it
WHO ACTS: workload owner. The ConfigMap key LOG_LEVEL is missing in pay-config.
FACTS:
  + kubelet: key "LOG_LEVEL" in ConfigMap "pay-config" not found
  + container has not started
NEXT: add LOG_LEVEL to ConfigMap pay-config
CHECK: kubectl rollout status deployment/pay -n prod
```

`--details` adds all the evidence with its points, the timeline and what changed.

It only reads. A fix is a preview until you confirm it.

Access to one namespace is enough. `scan` then covers that namespace and says so, and
`kubetective doctor` lists [what your account cannot see](docs/guide.md#with-access-to-one-namespace).

## What it does

- **Finds the cause.** 39 analyzers for crashes, memory, images, probes, scheduling, GPUs,
  storage, nodes, rollouts, autoscalers, services, certificates, network policies and the
  custom resources of operators.
- **Looks at one node.** `kubetective investigate node/worker-1` says why a node is not ready or
  takes no pods: a cordon, a taint, a GPU that is gone, no room, a volume that hangs. See
  [nodes](docs/guide.md#nodes).
- **Checks before an upgrade.** `kubetective upgrade-check` lists what stops or hurts a drain:
  budgets that never let a pod go, pods that fit nowhere else, data on a node. See
  [before an upgrade](docs/guide.md#before-an-upgrade).
- **Names the disk that is full.** "No space left on device" can mean a claim, a volume in memory,
  the disk of the node, a quota or no disk at all. The report says
  [which one](docs/guide.md#disk-full).
- **Finds the change.** It reads commits from Git, Flux and Argo CD, and what the last rollout
  changed.
- **Lists what changed.** `kubetective changes` puts new versions, syncs, scaling, nodes, webhooks
  and policies [in one list](docs/guide.md#what-changed). It says what it cannot see, and it blames
  nothing.
- **Finds what failed silently.** `scan` also lists [updates](docs/guide.md#failed-updates) of
  Flux and Argo CD that did not go in while the old pods still run, and
  [custom resources](docs/guide.md#custom-resources) that are not ready.
- **Finds what they share.** When many workloads fail at once, `scan` says what they
  [have in common](docs/guide.md#what-broken-workloads-have-in-common): a node, a zone, a storage
  class, a service that is down, a registry or a deploy. With the numbers of the healthy pods.
- **Answers many alerts at once.** A group of Alertmanager or Grafana gets
  [one reply](docs/alerts.md#many-alerts-one-answer): the common cause, the alerts it explains, and
  the ones it does not explain.
- **Says who acts.** The owner of the workload, whoever set the rules of the cluster, or the
  team that runs it. If the facts do not settle it, the answer is
  [unclear](docs/guide.md#who-acts).
- **Shows risks.** A scan also lists webhooks that can stop every new pod, and certificates that
  are not renewed, [apart from what is broken](docs/guide.md#risks).
- **Follows dependencies.** If a database is down, it blames the database, not the application
  that needs it.
- **Remembers.** Every investigation is a file. Replay it, share it without names, or see what
  fixed the same problem last time.
- **Takes your rules.** Add causes of your own [in YAML](docs/rules.md).

## Where it runs

| | |
|---|---|
| Terminal | `kubetective`, or `kubectl investigate` as a plugin |
| Browser | [`kubetective serve`](docs/api.md#web-console), with a REST API |
| AI agents | `claude mcp add kubetective -- kubetective mcp`, read-only, plus an [agent skill](skills/kubernetes-incident-investigation/SKILL.md) |
| Pull requests | [GitHub Action](docs/github-action.md) that explains a failed rollout |
| Alerts | [Replies](docs/alerts.md) in Slack and PagerDuty, or a [scheduled scan](deploy/scheduled-scan.yaml) |

Other ways to install: `go install github.com/GlediLami/kubetective/cmd/kubetective@latest`,
or a binary (Linux, macOS, and Windows from 1.6.0 on), package or container image from the
[releases](https://github.com/GlediLami/kubetective/releases/latest).

## How good is it

Four tests used incidents that it had never seen. The answers were written down first: once for
[1.6](hack/live/blind/second/answers.md), for 1.7 [once](hack/live/blind/third/answers.md) and
[once more](hack/live/blind/fourth/answers.md) after the misses of the first test were worked on,
and once for [1.8](hack/live/blind/fifth/answers.md).

| Version | New incidents | Right | Partly | Wrong |
|---|---|---|---|---|
| 1.6 | 21 | 15 | 4 | 2 |
| 1.7 | 24, mostly in what is new in 1.7 | 13 | 4 | 7 |
| 1.7, second test | 14 others | 6 | 3 | 5 |
| 1.6.1, for comparison | the same 14 | 3 | 4 | 7 |
| 1.8, broken or healthy workloads | 12 | 7 | 2 | 3 |
| 1.7.0, for comparison | the same 12 | 7 | 2 | 3 |
| 1.8, what is new in it | 6 others | 5 | 1 | 0 |

About half is the number to go by for hard incidents. In the test of 1.8, nine of the 12 workloads were
broken, and it named the cause of four. The three healthy ones raised no false alarm. For one
workload, 1.8 gives the same answers as 1.7.0. What it adds is nodes, upgrades, changes and shared
causes. It named the wrong side under WHO ACTS once in the first test of 1.7 and never since.
The [results of 1.8](hack/live/blind/fifth/results.md) list what it got wrong.
What was missed in the [first](hack/live/blind/third/results.md) and the
[second](hack/live/blind/fourth/results.md) test was worked on afterwards, so these incidents cannot
show whether it is better now.
133 recorded incidents, 75 of them from a real cluster, also run on every commit. All pass, but
the rules were written with them in view, so they only show that known bugs stay fixed. The
[scenario notes](scenarios/README.md) list each one, and the [guide](docs/guide.md#known-limits)
lists the limits.

## Contributing

The most useful contribution is a real incident, above all one it gets wrong.

```sh
kubetective report <incident-id> --cause "what it really was"
```

This writes a copy without names and prints a link to a filled-in issue. Nothing is sent
before you submit it. [CONTRIBUTING.md](CONTRIBUTING.md) shows how to turn an incident into a
test.

[![KubeTective MCP server](https://glama.ai/mcp/servers/GlediLami/kubetective/badges/score.svg)](https://glama.ai/mcp/servers/GlediLami/kubetective)

[Apache-2.0](LICENSE)

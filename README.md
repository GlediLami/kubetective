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
kubetective investigate deployment/checkout -n prod    # find the cause of one failure
kubetective investigate deployment/checkout -n prod --git-repo ~/code/manifests
```

```
ROOT CAUSE
  Configuration regression: commit f1e2457d (checkout: smaller footprint) preceded
  the failure. It changed memory limit of checkout: 256Mi to 32Mi

EVIDENCE
  ✓ commit f1e2457d: checkout: smaller footprint (+30)
  ✓ commit 0 min before onset (+25)
  ✓ the diff explains the failure: memory limit of checkout: 256Mi to 32Mi (+15)
  ✓ the last rollout made the same change (+10)
  ✓ mechanism: failure follows the change (+30)
```

<sub>Shortened. `kubetective demo` prints the whole report.</sub>

It only reads. A fix is a preview until you confirm it.

Access to one namespace is enough. `scan` then covers that namespace and says so, and
`kubetective doctor` lists [what your account cannot see](docs/guide.md#with-access-to-one-namespace).

## What it does

- **Finds the cause.** 33 analyzers for crashes, memory, images, probes, scheduling, GPUs,
  storage, nodes, rollouts, autoscalers, services, certificates, network policies and the
  custom resources of operators.
- **Finds the change.** It reads commits from Git, Flux and Argo CD, and what the last rollout
  changed.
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

On 21 incidents it had never seen, version 1.6 named the cause of 15. In 4 it was partly right
and in 2 it found nothing. That is the number to go by. The answers were
[written down first](hack/live/blind/second/answers.md), and the misses are fixed since then.
101 recorded incidents, 66 of them from a real cluster, also run on every commit. All pass, but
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

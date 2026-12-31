---
name: kubernetes-incident-investigation
description: >
  Investigate a broken Kubernetes workload with KubeTective and report the
  evidence-backed root cause. Use when a pod or deployment is in
  CrashLoopBackOff, OOMKilled, Pending, ImagePullBackOff, failing probes,
  restarting, or broke after a deploy, and when the user wants to know which
  Git or GitOps change caused it.
license: Apache-2.0
metadata:
  project: KubeTective
  repository: https://github.com/GlediLami/kubetective
  docs: https://gledilami.github.io/kubetective/
---

# Kubernetes incident investigation with KubeTective

KubeTective collects facts from the cluster (pods, events, logs, and optionally
Prometheus, Loki, Git, Flux, Argo CD), ranks possible causes with a rule
engine and prints the evidence behind every score. The verdict does not come
from a language model. Your job is to run it, read its output and report it
honestly.

## 1. Check that it is installed

```sh
kubetective version
```

If the command is missing, tell the user how to install it and stop until
they have:

```sh
brew install gledilami/kubetective/kubetective
# or
go install github.com/GlediLami/kubetective/cmd/kubetective@latest
```

Do not install software on the user's machine without asking.

## 2. Check the environment

```sh
kubetective doctor
```

It checks kubeconfig, cluster access, the incident store and any configured
Prometheus or Loki. It also lists what the account may not read. It exits non-zero on a failure. Report the failing line
and fix that first (wrong context, no RBAC, unreachable URL). Confirm the
current kube context with the user before investigating anything that looks
like production.

## 3. Pick the target and run the investigation

If the user does not name a workload, start with a ranked list of everything
that is broken:

```sh
kubetective scan --format=json          # add -n <namespace> to narrow it
```

An empty list is not proof that all is well. Tell the user what `too_early`, `notice`,
`unchecked` and `not_covered` say. `too_early` lists what began to fail a moment ago. Scan again after
some minutes.

Before a node is drained or a cluster is upgraded, use `kubetective upgrade-check --format=json` (1.8.0
or later). `blocks` stops the drain, `hurts` loses something. Tell the user what `unchecked` and
`not_covered` say.

From version 1.8.0 on, `groups` says what several broken workloads have in common. Start with
the object that it names. If its `basis` is `comparison`, call it a common trait and not the cause.
`kubetective changes --format=json` lists what changed in the last hours. It is a list and no
verdict. Do not blame a change because of its time alone.

Supported targets are `pod/<name>`, `deployment/<name>`, `statefulset/<name>`,
`daemonset/<name>`, `job/<name>`, `cronjob/<name>`, `service/<name>`,
`ingress/<name>`, `httproute/<name>`, `gateway/<name>`, `hpa/<name>` and `namespace/<name>`. Prefer a
deployment or a service. Job and CronJob need version 1.3.0, the three route kinds 1.4.0, `hpa` 1.8.1.

From version 1.7.0 on, `kustomization/<name>`, `helmrelease/<name>` and `application/<name>` say
why an update of Flux or Argo CD did not go in. A scan item with the `type` `custom-resource`
cannot be investigated. Look at it with `kubectl describe`.

From version 1.8.0 on, `node/<name>` says why a node is not ready or takes no pods. A node has no
namespace.

```sh
kubetective investigate deployment/<name> -n <namespace> --since=30m --format=json
```

Add sources when the user has them. They raise confidence and fill evidence
gaps:

- `--git-repo <path>` links the failure to a commit. Without it the engine
  only sees that the workload changed. Ask for the manifests repo path when
  the user suspects a recent deploy.
- `--prometheus-url <url>` for memory and CPU history.
- `--rules <file>` for the team's own rules, if they have a rules file.
- `--loki-url <url>` for logs beyond what the pod keeps.

Without a cluster you can show how it works: `kubetective demo`.

If the user has the MCP server configured (`kubetective mcp`), you can call
the `investigate`, `scan`, `upgrade_check`, `changes`, `replay`, `list_incidents`,
`read_incident` and `action_preview` tools instead of the CLI. All of them are read-only. Since v1.7.0
`investigate` returns a short answer. Set `detail` to `full` when you need the other causes,
the timeline or the points.

## 4. Read the result

From the JSON (or the text report, which needs `--details` for the full evidence) take:

- the top hypothesis: its claim, category and confidence,
- every evidence term and the points it added,
- `who` (v1.7.0 or later): who has to act, with the reason and what was not visible,
- `hint` in the short MCP answer, `HINT` in the text: a deploy shortly before the failure. Say that
  it is not proven,
- `check`: a read-only command that shows whether the fix worked,
- the EVIDENCE GAPS (sources that were not available),
- SEEN BEFORE (`seen_before`): an earlier incident with the same cause, and what
  fixed it,
- BLAST RADIUS (`dependents`): the workloads that call this one,
- the recommendation and the incident id.

## 5. Report without inventing causes

- State the root cause exactly as KubeTective names it, with the confidence
  and the evidence lines that support it. Quote the commit hash if one is
  named.
- Do not add a cause the evidence does not show. If you have your own theory,
  label it clearly as a guess and say what would confirm it.
- If the status is `UNKNOWN`, say that something is broken and the cause is not
  known. List what the report shows as broken, and suggest which source
  (`--git-repo`, Prometheus, Loki) or which manual check would narrow it down.
- If the status is `NODATA`, the target could not be read. That is not a healthy
  result. The first evidence gap says if the name does not exist. Check the name, the
  namespace and the permissions.
- Say who has to act only as `who` says it, together with its reason. `unclear` stays
  unclear. Never name a team or a person as the one at fault. A line about the owner is a
  label from the cluster, not a finding.
- "Upstream dependency" means the fault is in another service. Investigate that
  one next.
- Mention the evidence gaps. A missing source can hide the real cause.
- Known weak spots: a commit is linked by time and by what it changed, which is not
  proof. A NetworkPolicy is read, not tested. CPU throttling without Prometheus is
  inferred. A dependency that is configured only in a Secret or in code is not seen.

## 6. Remediation

Remediation is read-only by default.

```sh
kubetective action <incident-id>
```

This previews the change. Never run `--apply <action-id> --yes` without the
user's explicit approval for that specific action.

## After the fix

When the user confirms what fixed it, offer to write it down. The next report
with the same cause shows it:

```sh
kubetective incidents resolve <incident-id> "rolled back 9f2c1a7"
```

## Sharing

To share an incident with someone else, sanitize it first. It redacts
identifiers and free text but keeps the verdict:

```sh
kubetective sanitize <incident-id>
```

If the verdict was wrong, offer `kubetective report <incident-id> --cause "<real cause>"`.
It writes a copy without names and prints a link to a public GitHub issue. The user reads
the file and submits it. Never submit it for them.

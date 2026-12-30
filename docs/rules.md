# Your own rules

The built-in analyzers know Kubernetes. They do not know your systems. A rule adds
one cause that only makes sense in your clusters, without a change to the code.

A rule names the facts of an incident and the cause they stand for. When all of its
conditions match, the cause joins the ranking with a score, like a built-in one.

```yaml
# rules.yaml
rules:
  - id: vault-sealed
    title: Vault is sealed
    cause: Vault is sealed, so {name} cannot read its secrets
    action: Unseal Vault, then restart the pod. Runbook 12.
    severity: critical
    when:
      - kind: log.snippet
        field: lines
        matches: "(?i)vault is sealed"
```

```sh
kubetective rules check rules.yaml
kubetective investigate deployment/checkout -n prod --rules rules.yaml
```

Set it once with `rules:` in `kubetective.yaml` or with `KUBETECTIVE_RULES`. The value
is a file, or a directory with `.yaml` files. `scan`, `serve`, `mcp`, `alert` and `replay`
use the rules too. A file with a mistake stops the command, so a typo cannot switch off a
rule without a word.

## A rule

| Field | |
|---|---|
| `id` | Lower-case letters, digits and dashes. Required |
| `cause` | The sentence shown as the root cause. `{kind}`, `{namespace}` and `{name}` are filled in. Required |
| `when` | Conditions that must all match. Required |
| `unless` | Conditions that switch the rule off. One match is enough |
| `title` | Short name for lists. The default is the id |
| `action` | The recommendation |
| `who` | [Who has to act](guide.md#who-acts): `workload`, `cluster-setup`, `platform` or `unclear` (default) |
| `severity` | `critical`, `high` (default), `warning` or `info` |

## A condition

| Field | |
|---|---|
| `kind` | The kind of fact. `kubetective rules kinds` lists them. Required |
| `field` | A field of the fact. Use a dot for nested fields. In a list, one matching element is enough |
| `equals`, `contains`, `matches`, `above`, `below` | The test. Use one. `matches` takes a regular expression. Without a test, the field only has to be there |
| `weight` | How much it counts: `decisive` (40, default), `primary` (30), `strong` (25), `corroborating` (20), `supporting` (15) or `contextual` (10) |
| `label` | The text in the evidence list. The default shows the value that matched |
| `anywhere` | `true` looks at every resource in the report, for example the node. The default is the resource of the first condition |

A matching rule gets 30 points for the match, plus the weights of its conditions. One
decisive condition gives 94%, a little more than a plain crash loop. Use a lower weight
if the fact is only a hint.

## Facts you can use

| Kind | Fields |
|---|---|
| `log.snippet` | `lines` |
| `container.waiting` | `container`, `reason`, `message`, `last_reason`, `last_exit_code`, `restarts` |
| `container.terminated` | `container`, `reason`, `message`, `exit_code`, `restarts`, `pod_age_seconds` |
| `container.spec` | `container`, `image`, `limits`, `requests`, `injected.field`, `injected.by_kind`, `config_mounts.object_name` |
| `event.recorded` | `reason`, `message`, `type`, `count` |
| `node.condition` | `type`, `status`, `reason`, `message` |
| `pod.state` | `phase`, `reason`, `message`, `node`, `restarts` |
| `pods.lost` | `count`, `span_seconds`, `last_seconds`, `reason`, `message` of a StatefulSet or DaemonSet whose pods fail one after the other |
| `pvc.state` | `phase`, `requested`, `provisioner`, `provisioner_workload`, `provisioner_problem` |
| `cronjob.state` | `concurrency_policy`, `active_job`, `active_seconds`, `skipped`, `replaced` |
| `dns.state` | `ready`, `total`, `failing_pod`, `failing_reason` |
| `dependency.state` | `service`, `ready_endpoints`, `via`, `blocked_by` |
| `git.commit` | `message`, `files`, `author`, `changes.field` |
| `route.state` | `class`, `backends.service`, `backends.port` |

A rule sees no warning events of a pod whose trouble is over. An example is
`FailedMount` for a pod that runs now. The timeline of the report still shows them.

To see every field, open a recording in `~/.kubetective/incidents`. It has one fact per
line.

## More examples

A new version of a shared library is a known problem, unless the pod ran out of memory:

```yaml
rules:
  - id: payments-sdk-3
    cause: "{name} runs an image with payments SDK 3, which fails without PAY_REGION"
    action: Set PAY_REGION, or go back to SDK 2
    when:
      - {kind: log.snippet, field: lines, contains: "PAY_REGION is required"}
      - {kind: container.spec, field: image, matches: "-sdk3", weight: supporting}
    unless:
      - {kind: container.terminated, field: reason, equals: OOMKilled}
```

A pool of old nodes is known to lose its disks:

```yaml
rules:
  - id: old-node-pool
    cause: "{name} runs in the old node pool, where disks fail"
    when:
      - {kind: pod.state, field: node, matches: "^pool-old-", weight: supporting}
      - {kind: event.recorded, field: reason, equals: FailedMount}
```

## Try a rule on old incidents

```sh
kubetective incidents
kubetective replay <incident-id> --rules rules.yaml
```

A replay needs the same rules to give the same verdict. The recording holds the facts, not
the rules.

## What a rule cannot do

- It reads only the facts that were collected. It makes no requests of its own.
- It never changes the score of another cause.
- It cannot run commands. `action` is text.
- `kubetective benchmark` and `evaluate` ignore your rules.

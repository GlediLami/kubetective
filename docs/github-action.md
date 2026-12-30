# GitHub Action

The action runs after your deploy step. It waits for the rollout. If the
rollout fails, it investigates, writes the cause and the commit into one pull
request comment, and fails the job.

The first release with the action is v1.1.0.

## Example

```yaml
name: deploy

on:
  push:
    branches: [main]

permissions:
  contents: read
  pull-requests: write

jobs:
  prod:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0 # the commit search needs the git history

      - name: Set up cluster access
        env:
          KUBECONFIG_DATA: ${{ secrets.KUBECONFIG_DATA }}
        run: |
          umask 077
          printf '%s' "$KUBECONFIG_DATA" > "$RUNNER_TEMP/kubeconfig"
          echo "KUBECONFIG=$RUNNER_TEMP/kubeconfig" >> "$GITHUB_ENV"

      - name: Deploy
        run: kubectl apply -n prod -f k8s/

      - uses: GlediLami/kubetective@v1.6.0
        with:
          namespace: prod
          target: |
            deployment/checkout
            statefulset/orders
```

`KUBECONFIG_DATA` is a secret that you create. Any other login works too, as
long as `kubectl` works in the step before the action.

On a push, the comment goes to the pull request that brought in the commit. On
a `pull_request` event, it goes to that pull request. Without a pull request,
the report is only in the job summary.

## Permissions

| Permission | Why |
|---|---|
| `contents: read` | check out the code and find the pull request of a commit |
| `pull-requests: write` | write the comment |

In the cluster, the action only reads. The ClusterRole in
[deploy/rbac.yaml](../deploy/rbac.yaml) is enough for it, and [deploy/rbac-namespace.yaml](../deploy/rbac-namespace.yaml) when it checks
one namespace. Your own deploy step
needs more than that.

## Inputs

| Input | Default | Meaning |
|---|---|---|
| `target` | required | `deployment/NAME`, `statefulset/NAME` or `daemonset/NAME`. Separate several with spaces or newlines, up to 20. |
| `namespace` | `default` | Namespace of the targets. |
| `timeout` | `5m` | How long to wait for all targets together. |
| `since` | `30m` | How far back to look. If `timeout` plus 10 minutes is longer, that is the default. |
| `version` | `v1.6.0` | KubeTective release to download. |
| `context` | current context | Kubeconfig context. |
| `git-repo` | the workspace | Git checkout with your manifests. |
| `comment` | `true` | Set `false` to write only the job summary. |
| `github-token` | the job token | Token for the comment. |
| `prometheus-url` | none | Prometheus base URL for metric evidence. |

## Outputs

| Output | Meaning |
|---|---|
| `result` | `healthy` or `failed` |
| `report` | Path of the full markdown report. Empty when the rollout is healthy. |

The action fails the step when the rollout fails. Use `if: always()` on a later
step that reads the outputs.

## The comment

A shortened example:

> ## Rollout failed: `deployment/checkout` in `prod`
>
> Deployed commit: 9f2c1a7d. Workflow run
>
> ## INCIDENT: `deployment/prod/checkout`
>
> | Status | Severity | Confidence |
> |---|---|---|
> | OOMKILLED | HIGH | 97% |
>
> ### ROOT CAUSE
>
> **Configuration regression: commit 9f2c1a7d (checkout: bump CACHE_SIZE 5000 -> 50000) preceded the failure**
>
> **WHO ACTS: workload owner.** The container went over its own memory limit of 1Gi. It came after commit 9f2c1a7d. The node looks healthy.
>
> ### EVIDENCE
>
> - ✓ commit 9f2c1a7d: checkout: bump CACHE_SIZE 5000 -> 50000 (+30)
> - ✓ commit 6 min before onset (+25)
> - ✓ workload observed changed in window (+10)
> - ✓ mechanism: failure follows the change (+30)
>
> ### RECOMMENDATION
>
> - **read the diff of commit 9f2c1a7d, and revert it if it explains the failure** (risk: medium). configuration regression: the change is temporally correlated with the incident onset
>
> How to check: `kubectl rollout status deployment/checkout -n prod`

`kubetective demo --format=markdown` prints the full version of this report.
[Who acts](guide.md#who-acts) tells the author whether to change this pull request or to ask
somebody else. It needs v1.7.0 or later. The comment shows the
[name of an owner](guide.md#the-name-of-the-owner) only when you set `KUBETECTIVE_OWNER_KEYS`,
because a pull request can be public.

There is one comment per workflow, job, context, namespace and set of targets.
Matrix jobs that differ only in their kubeconfig need a `context`, or they share
one comment.
The next run for the same pull request updates it. When the rollout works
again, the comment says so. A first healthy rollout writes no comment.

## What happens when something else breaks

- The investigation fails: the job still fails, and the log has the error.
- The download does not match its checksum: the file is not used, and the job
  still fails because of the rollout.
- The comment cannot be written: you get a warning. The report is in the job
  summary.

## Limits

- The runner must reach the cluster and needs `kubectl`. The comment also needs
  `gh` and `jq`. GitHub's Ubuntu runners have all three.
- Linux and macOS runners only.
- Pull requests from forks get a read-only token, so they get no comment.
- The commit search reads git history. Without `fetch-depth: 0` it can miss the
  commit, and the action prints a warning.
- If a fix comes in through a new pull request, the old comment on the first
  pull request stays as it was.
- `kubectl rollout status` does not support the `OnDelete` update strategy, so
  those workloads count as failed.
- The action checks the download against the checksum file of the same release.
  It does not check the signature of that file. [SECURITY.md](../SECURITY.md)
  shows how to do that by hand.
- The comment and the job summary can be read by everyone who can read the
  repository. They name your workloads, and a cause can quote a line of the application
  log. Secrets are scrubbed first, but use
  `comment: false` in a public repository if the names are private too. The
  job summary is still written.

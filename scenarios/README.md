# Scenarios — the open benchmark suite

One directory per scenario:

```
scenarios/config-regression/
├── scenario.yaml     # ground truth + declared mutations
└── record.jsonl      # recorded investigation, replayed by the gate
```

`kubetective benchmark` is the contribution rule for new analyzers: an analyzer
ships with a scenario, and the suite must stay green.

## What the suite measures

Four gates, each answering a different question.

| Gate | Question | Failure means |
|---|---|---|
| **Scenario** | Does the engine reach the right verdict? | the diagnosis is wrong |
| **Mutation** | Is the verdict *caused* by the evidence? | the engine pattern-matched its way to a right answer |
| **Noise** | Does the verdict survive cluster scale? | the engine is distractible |
| **False positive** | Does the engine stay quiet when nothing is wrong? | it invents incidents |

Every scenario also says who has to act, with `who` under `ground_truth`: `workload`,
`cluster-setup`, `platform`, `unclear`, or `none` when nothing is wrong. The benchmark counts
how many answers were right, unclear and wrong. An answer that is `unclear` where you know the
side is allowed. A wrong side fails the gate, also in an advisory scenario:

```
who acts:      109 right, 24 unclear, 0 wrong (only wrong ones fail the gate)
```

The mutation gate is the one worth explaining. A suite where every scenario
passes cannot distinguish an engine that reasons from one that keys on which
analyzer happened to fire — both score a clean sweep. So each scenario also
declares what its verdict *depends on*:

```yaml
mutations:
  - name: without-the-commit
    reason: >-
      The commit is what makes this a regression rather than an ordinary OOM.
      Remove the attribution and the verdict must fall back to the mechanism.
    remove_kinds: [git.commit]
    expect_category: memory
```

The gate deletes that evidence, replays, and requires the verdict to move as
declared. One of them is inverted on purpose
(`oom-after-deploy/termination-records-are-redundant`) and asserts the verdict
must *not* move — documenting where the engine's redundancy actually lies.

## The hard set

Three scenarios leave room for doubt. Up to version 1.4 the engine got them wrong and
they were marked `advisory: true`. They pass now and gate the build:

| Scenario | The ambiguity |
|---|---|
| `ambiguous-oom-or-node` | A pod OOMKills; the node reports memory pressure — afterwards. Did the node starve the pod, or the pod the node? |
| `ambiguous-stale-commit` | A commit landed 52 minutes before the crash. Present, plausible, and probably irrelevant. |
| `ambiguous-probe-or-crash` | Probes fail and the container exits 1 — the same fact from two angles. |

They exist for a reason that is easy to miss: **a benchmark the engine never
fails cannot calibrate confidence.** Expected calibration error is
`|confidence − accuracy|`, so at 100% accuracy the error-minimising policy is to
answer 100% every time — and a fit against such a suite learns exactly that.
Confidence can only be calibrated against predictions that were wrong.

The hard set supplied those until it was solved. Since then no scenario fails, and
`benchmark --adopt` refuses to fit. That is the right answer until somebody sends an
incident that the engine gets wrong. Such a case is marked `advisory: true`: it reports,
it calibrates, and it never breaks CI.

It took until the suite was 71% accurate for a calibrated temperature to be
adoptable at all. At 89% — the number before the live coverage-gap scenarios
landed — every fit was refused, correctly: a default temperature is hard to beat
out-of-sample when there is almost nothing for it to get wrong.

## Current suite (138)

**From a live cluster (75).** Recorded on real kind clusters with real kubelet
events and container logs, then sanitised. The first six:

| Scenario | What it is | Engine 1.0 | Engine 1.1 |
|---|---|---|---|
| `live-oom-config-regression` | OOMKill traced to the commit that caused it | correct, 97% | correct, 97% |
| `live-missing-secret-mount` | Pod mounts a Secret that was never created | wrong, `config-regression` 79% | correct, 91% |
| `live-ephemeral-storage-evict` | Container writes past its emptyDir limit and is evicted | wrong, `config-regression` 79% | correct, 91% |
| `live-cpu-throttle-probe` | A 10m CPU limit starves the liveness probe | wrong, `probe` 91% | correct, 79% |
| `live-init-blocked` | An init container waits for a Service nobody deployed | wrong, `config-regression` 79% | correct, 59% |
| `live-upstream-dependency` | Frontend readiness fails because its backend never started | wrong, `probe` 87% | wrong, `probe` 87% |

All of them gate the build now. The new analyzers were written with these
recordings in view, so passing them shows the bug is gone. It does not show how
well the analyzers do on incidents nobody has recorded yet.

`live-upstream-dependency` was a miss up to version 1.4. The recording was made before the
engine collected dependencies, so the broken backend is not in the file. The engine now sees
that the probe asks another address and gets no answer. It says that, at 76%, and does not
claim to know more.
`upstream-dependency` is the same incident with that fact recorded.

The next 26 come from [hack/live](../hack/live), which breaks one thing after the
other in a throwaway cluster. The faults are injected and the applications are small.
The states, events, exit codes and times are real. Version 1.3 ran on 23 of them before
any rule for 1.4 was written, and named the right cause for 18. That is 78% of incidents
the engine had not seen. Four of the five misses were
put in because 1.3 was known not to cover them, so a random set would look different. The other three
need facts that 1.3 did not collect.

| Scenario | What is wrong | Engine 1.3, unseen |
|---|---|---|
| `live-migration-job-no-db` | The migration Job cannot resolve its database, because the Service it calls does not exist. | right |
| `live-cronjob-bad-flag` | The command of the CronJob has an invalid flag, so every run fails. | right |
| `live-over-quota` | The pods need 512Mi and the namespace quota is lower, so the API server refuses them. | right |
| `live-image-tag-typo` | The image tag does not exist in the registry. | right |
| `live-readonly-rootfs` | The application cannot write its cache to a read-only root file system. | right, but only as a crash loop |
| `live-root-not-allowed` | The kubelet refuses to start a container that would run as root. | right |
| `live-slow-start-liveness` | The liveness probe starts too early and kills the application before it listens. | wrong, `crashloop` |
| `live-readiness-wrong-port` | The readiness probe checks port 8080, and nginx listens on 80. | right |
| `live-service-label-typo` | The Service selector says app=profiles, and the pods have app=profile. | right |
| `live-service-port-name` | The targetPort of the Service is the name "web", which no container port has. | right |
| `live-configmap-key-missing` | The ConfigMap has no key SMTP_PORT, so the kubelet cannot create the container. | right |
| `live-no-storage-class` | The StorageClass fast-ssd does not exist, so the volume claim never binds. | right, with an empty reason |
| `live-node-selector-nowhere` | No node has the label that the pod selects. | right |
| `live-pod-finalizer` | Nobody removes the finalizer of the deleted pod. | right |
| `live-lb-pending` | No load balancer controller runs in the cluster. | right |
| `live-crash-missing-env` | A required env variable is not set. | right, but only as a crash loop |
| `live-backend-down` | The api that the storefront calls is in a crash loop. | right |
| `live-db-in-configmap` | The database that the ConfigMap names is down. | wrong, `crashloop` |
| `live-netpol-blocks-db` | The NetworkPolicy of the database has no rule for this workload. | wrong, `crashloop` |
| `live-ingress-wrong-service` | The Ingress names port 8080 of a Service that has port 80, and a class that does not exist. | no verdict |
| `live-commit-lowers-memory` | The commit lowered the memory limit below what the application needs. | right, without the reason |
| `live-commit-unrelated` | The queue was scaled to zero. The commit changed only a comment. | wrong, `config-regression` |
| `live-egress-policy-no-dns` | The egress policy has no rule for DNS, so the pod cannot resolve the name of its database. | not recorded |
| `live-gateway-route-no-service` | The HTTPRoute sends traffic to a Service that does not exist. | not supported |
| `live-certificate-no-issuer` | The issuer of the certificate does not exist, so it was never issued. | not supported |
| `live-node-stopped` | The kubelet of the node stopped answering, because the node is off. | right |

Version 1.4 gets all 26 right, and its rules were written with these recordings in view.
`live-egress-policy-no-dns` was wrong in its first run and was fixed afterwards.

Another 26 are from the [blind test](../hack/live/blind) for version 1.6. The first set has 31
incidents in areas the engine was weak in: rollouts, drains, GPUs, autoscalers and operators. Version
1.5.2 got 8 right, 16 partly and 7 wrong. The second set has 21 new ones, made after the fixes, and
the first run got 15 right, 4 partly and 2 wrong. The most useful of both are here, with the grade
of the first run.

| Scenario | What is wrong | First run |
|---|---|---|
| `live-sts-rollout-stops` | The last rollout changed the command, and the process exits with an unknown flag. | partly (1.5.2) |
| `live-sts-partition` | The partition of the update strategy keeps every pod on the old version. | wrong (1.5.2) |
| `live-ds-on-delete` | OnDelete updates a pod only after somebody deletes it. | wrong (1.5.2) |
| `live-deployment-paused` | The Deployment is paused, so the change is not rolled out. | wrong (1.5.2) |
| `live-drain-blocked` | The budget wants one pod available, and there is only one. | wrong (1.5.2) |
| `live-gpu-not-offered` | No node has this device, or its device plugin does not run. | partly (1.5.2) |
| `live-gpu-in-use` | The only GPU is in use. | partly (1.5.2) |
| `live-gpu-taint` | The taint of the GPU node keeps the pod away. | partly (1.5.2) |
| `live-node-cordoned` | The only node that fits is cordoned. | partly (1.5.2) |
| `live-scheduling-gate` | The pod waits for its scheduling gate. | right (1.6) |
| `live-model-loads-slowly` | The startup probe gives up before the model is loaded. | partly (1.5.2) |
| `live-gpu-memory-full` | The GPU has not enough memory. | partly (1.5.2) |
| `live-hpa-no-adapter` | The external metrics API is not there. | wrong (1.5.2) |
| `live-hpa-no-request` | The container has no CPU request. | wrong (1.5.2) |
| `live-operator-down` | The operator is down, so nobody creates the Secret. | partly (1.5.2) |
| `live-custom-resource-not-ready` | The Database resource is not ready, because its storage quota is used up. | partly (1.5.2) |
| `live-certificate-secret-missing` | The issuer of the certificate does not exist. | right (1.6) |
| `live-apiservice-down` | The APIService does not answer, so nobody can list what is left. | wrong (1.5.2) |
| `live-wrong-port` | The port in the configuration is wrong. | partly (1.5.2) |
| `live-upstream-scaled-down` | The Deployment behind the service has 0 replicas. | right (1.6) |
| `live-rbac-denied` | A Role for this ServiceAccount is missing. | partly (1.5.2) |
| `live-wrong-architecture` | The binary does not fit the CPU of the node. | partly (1.5.2) |
| `live-service-scaled-down` | The Deployment has 0 replicas. | partly (1.5.2) |
| `live-readiness-gate` | The controller that sets the condition of the readiness gate does not do it. | wrong (1.6) |
| `live-job-suspended` | spec.suspend is true. | wrong (1.6) |
| `live-unrelated-custom-resource` | The variable DATABASE_URL is not set. | right (1.6) |

One is from the test of version 1.6.1 on a kind cluster: `live-restarted-once`. The container ended
once with an error, and the pod is ready since then. The verdict was wrong at first, "something is
broken".

Seven are from the third [blind test](../hack/live/blind/third/results.md), for version 1.7. Four of
them carry facts that were added by hand, because the version that recorded them did not read
these. So they show that the rule works on such facts. They do not show that the facts are
collected. Tests with a fake cluster do that.

| Scenario | What is wrong | First run | Added by hand |
|---|---|---|---|
| `live-cronjob-run-never-ends` | A run waits for a lock, and `Forbid` skips the runs after it. | wrong | `cronjob.state` |
| `live-volume-provisioner-down` | The provisioner of the volume is scaled to 0. | wrong | the provisioner and its Deployment |
| `live-partner-times-out` | The connection to a partner times out, and the probe says nothing. | partly | |
| `live-oom-at-a-default-limit` | The memory limit is the default of a LimitRange. | partly, with the wrong side | who set the limit |
| `live-config-file-broken` | A value in the ConfigMap has the wrong type. | right, with the wrong next step | the mount of the ConfigMap |
| `live-cluster-dns-down` | The cluster DNS does not start, and the probe says nothing. | wrong | |
| `live-pending-on-dead-node` | The only node does not report, and the scheduler only names the taint. | partly | |

Two are from a kind cluster with Kueue, made for version 1.6.1: `live-kueue-queue-missing` (the
LocalQueue does not exist) and `live-kueue-exceeds-max-quota` (the Job asks for more than the whole
queue can give). The cause was right at first, and the advice to wait for the queue was wrong.

Four are from a cluster with Argo CD and Flux, recorded while version 1.6.1 was tested. Each one
is a mistake that version made.

| Scenario | What is wrong | First run |
|---|---|---|
| `live-argocd-two-syncs` | The first of two syncs set an image that does not exist. | named the second commit |
| `live-flux-later-commit` | Somebody broke the data by hand, and no commit did it. | named a commit that came 15 minutes later |
| `live-crash-before-rollout` | A setting is missing, before the last rollout and after it. | said that the rollout brought it |
| `live-flux-change-not-applied` | Nothing. The newest commit was not applied, and the workload is healthy. | did not mention it |

The repeat of that test found more:

| Scenario | What is wrong | First run |
|---|---|---|
| `live-ready-after-failed-scheduling` | Nothing. The pod waited for a node for a few seconds, and runs since then. | said that the pod cannot be scheduled |
| `live-liveness-port-closed` | The probe asks a port that the application never opens. | said that the application starts slowly |
| `live-argocd-same-second` | A commit set an image that does not exist, and was synced twice within a second. | named the good commit before it |

**From the fake cluster (22).** `upstream-dependency`, `upstream-two-hops`,
`init-waits-for-dead-service`, `missing-configmap-key`,
`service-selects-nothing` and `unexplained-not-ready` are recorded from
`internal/cli/diagnose_test.go`. The collector and the engine are the real ones.
The cluster behind them is not.

Eight more come from `TestWorkloadScenarios` in
`internal/cli/diagnose_workloads_test.go`. They cover failures without a crash loop:
`quota-exceeded`, `node-not-ready`, `loadbalancer-pending`, `volume-multi-attach`,
`sandbox-cni-failure`, `command-not-found`, `failed-job` and `namespace-terminating`.
The messages in them are written after real ones. `hack/smoke-container.sh` makes the
quota, load balancer, command, Job and namespace cases happen in a real kind cluster.

Ten come from `internal/cli/diagnose_disk_test.go`, about "no space left on device":
`disk-claim-full`, `disk-memory-volume-full`, `disk-node-full`, `disk-etcd-quota`,
`disk-of-another-database`, `disk-file-watches`, `disk-full-then-cannot-save`, and
`disk-line-of-a-healthy-pod`, where nothing is wrong. In `disk-full-then-a-setting` and
`disk-volume-with-room` the disk must not be blamed: a later error names another reason, or
Prometheus measured a volume with room.

Seven come from `internal/cli/diagnose_nodes_test.go`. Their target is a node:
`node-runtime-down`, `node-cordoned`, `node-gpu-gone`, `node-gpu-not-listed`,
`node-volume-does-not-detach`, `node-pods-fail-here-only`, and `node-of-the-control-plane`, where nothing is wrong.

Two come from `TestPausedScenarios` in `internal/cli/diagnose_paused_test.go`.
`suspended-kueue` is a Job that waits for quota in a Kueue queue, and
`scaled-to-zero-on-purpose` is a Deployment that the dependency-watchdog of Gardener
scaled to 0. `live-job-suspended` and `live-service-scaled-down` are the same cases
without a queue and without a mark. There the advice to start them is right.

Two come from `internal/cli/diagnose_risks_test.go`. `webhook-without-endpoints` is a
Deployment whose pods are refused, because the policy engine behind a webhook crashes.
`certificate-renewal-late` is a certificate that still works and is not renewed.

Four come from `TestScanWithFluxAndOperators` in `internal/cli/scan_updates_test.go`.
`flux-chart-version-missing`, `flux-webhook-denies`, `flux-health-check` and
`flux-dependency-waits` are updates that Flux could not bring in. The messages are written
after those in the source of the Flux controllers.

Four come from `internal/cli/blind5_test.go`, after the misses of the blind test of 1.8.
`webhook-certificate-of-another-ca` is a webhook that refused the connection first and has the wrong
certificate now. In `liveness-timeout-behind-readiness` the liveness probe kills, and the newest event is
one of the readiness probe. `host-network-dns` is a pod with `hostNetwork` that asks the DNS of its node.
In `volume-on-another-node` the volume is on another node than the ones that the pod asks for.

`unexplained-not-ready` checks that the engine says `UNKNOWN` when nothing in the
record names a cause.

**Hard set (4).** The three ambiguous scenarios above, and
`live-upstream-dependency`.

All scenarios gate the build. In several of them the right verdict has to beat a
plausible competitor: `config-regression` must beat plain memory, `dns-failure`
must beat crashloop, `node-pressure` must beat per-pod memory, and
`upstream-dependency` must beat the failing probe.

## Contributing a scenario

```sh
kubetective investigate deployment/checkout --since=30m   # 1. record it
kubetective scenario new <incident-id> --name my-incident # 2. draft it
$EDITOR scenarios/my-incident/scenario.yaml               # 3. correct it
kubetective benchmark                                     # 4. prove it
```

Step 2 does the mechanical work. It sanitises the record (pseudonymised
identifiers, scrubbed free text — verdict-preserving, with a gate asserting
it), replays it to see what the engine concludes, then removes each
observation kind in turn to find which evidence the verdict rests on. Kinds
that change the verdict become proposed mutations.

Step 3 is the part only you can do. **The draft carries the engine's own
answer, which is not ground truth.** Committing it unedited produces a
scenario that can only ever confirm what the engine already thinks. Decide
what actually happened; if the engine got it wrong, keep the true answer and
mark it `advisory: true`. Fill in `who` from what happened, not from what
the report says. The draft leaves it open for that reason.

A scenario the engine fails is worth more than one it passes — see the hard
set above for why.

If the incident is one where the honest answer is "it could be either", mark it
`advisory: true` and say why in the description. Those are the most valuable
contributions the suite can receive.

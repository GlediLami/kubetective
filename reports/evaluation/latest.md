# KubeTective Evaluation Report

- engine: `v1.8.0`
- date: 2026-12-31 09:40:27 UTC
- suite: 138 scenarios

## Scenario results

| scenario | status | expected | top category | score | time | failures |
|---|---|---|---|---:|---:|---|
| ambiguous-oom-or-node | PASS | memory | memory | 91% | 1ms | - |
| ambiguous-probe-or-crash | PASS | crashloop | crashloop | 89% | 1ms | - |
| ambiguous-stale-commit | PASS | crashloop | crashloop | 89% | 0s | - |
| bad-readiness-probe | PASS | probe | probe | 91% | 0s | - |
| certificate-renewal-late | PASS | certificate | certificate | 89% | 0s | - |
| command-not-found | PASS | container-start | container-start | 95% | 1ms | - |
| config-regression | PASS | config-regression | config-regression | 97% | 0s | - |
| crashloop | PASS | crashloop | crashloop | 89% | 2ms | - |
| disk-claim-full | PASS | storage-exhaustion | storage-exhaustion | 98% | 2ms | - |
| disk-etcd-quota | PASS | storage-exhaustion | storage-exhaustion | 97% | 1ms | - |
| disk-file-watches | PASS | storage-exhaustion | storage-exhaustion | 97% | 1ms | - |
| disk-full-then-a-setting | PASS | crashloop | crashloop | 92% | 2ms | - |
| disk-full-then-cannot-save | PASS | storage-exhaustion | storage-exhaustion | 98% | 1ms | - |
| disk-line-of-a-healthy-pod | PASS | - | - | - | 0s | - |
| disk-memory-volume-full | PASS | storage-exhaustion | storage-exhaustion | 97% | 1ms | - |
| disk-node-full | PASS | storage-exhaustion | storage-exhaustion | 97% | 1ms | - |
| disk-of-another-database | PASS | storage-exhaustion | storage-exhaustion | 97% | 1ms | - |
| disk-volume-with-room | PASS | crashloop | crashloop | 92% | 2ms | - |
| dns-events-only | PASS | crashloop | crashloop | 89% | 0s | - |
| dns-failure | PASS | dns | dns | 95% | 0s | - |
| failed-job | PASS | job-failure | job-failure | 92% | 0s | - |
| flux-chart-version-missing | PASS | failed-update | failed-update | 87% | 1ms | - |
| flux-dependency-waits | PASS | update-waiting | update-waiting | 91% | 0s | - |
| flux-health-check | PASS | failed-update | failed-update | 91% | 1ms | - |
| flux-webhook-denies | PASS | failed-update | failed-update | 91% | 1ms | - |
| gitops-drift | PASS | config-regression | config-regression | 91% | 1ms | - |
| healthy | PASS | - | - | - | 0s | - |
| host-network-dns | PASS | dns | dns | 97% | 2ms | - |
| hpa-at-max | PASS | crashloop | crashloop | 89% | 0s | - |
| hpa-target-missing | PASS | autoscaling-broken | autoscaling-broken | 92% | 0s | - |
| imagepull | PASS | image | image | 89% | 1ms | - |
| init-waits-for-dead-service | PASS | upstream-dependency | upstream-dependency | 95% | 2ms | - |
| live-apiservice-down | PASS | stuck-terminating | stuck-terminating | 94% | 0s | - |
| live-argocd-same-second | PASS | config-regression | config-regression | 91% | 2ms | - |
| live-argocd-two-syncs | PASS | config-regression | config-regression | 91% | 1ms | - |
| live-backend-down | PASS | upstream-dependency | upstream-dependency | 92% | 1ms | - |
| live-certificate-no-issuer | PASS | certificate | certificate | 85% | 2ms | - |
| live-certificate-secret-missing | PASS | custom-resource | custom-resource | 91% | 1ms | - |
| live-cluster-dns-down | PASS | dns | dns | 95% | 3ms | - |
| live-commit-lowers-memory | PASS | config-regression | config-regression | 99% | 1ms | - |
| live-commit-unrelated | PASS | upstream-dependency | upstream-dependency | 85% | 2ms | - |
| live-config-file-broken | PASS | crashloop | crashloop | 96% | 3ms | - |
| live-configmap-key-missing | PASS | missing-config | missing-config | 91% | 1ms | - |
| live-cpu-throttle-probe | PASS | cpu-throttling | cpu-throttling | 79% | 1ms | - |
| live-crash-before-rollout | PASS | crashloop | crashloop | 92% | 2ms | - |
| live-crash-missing-env | PASS | crashloop | crashloop | 92% | 1ms | - |
| live-cronjob-bad-flag | PASS | job-failure | job-failure | 95% | 10ms | - |
| live-cronjob-run-never-ends | PASS | job-failure | job-failure | 92% | 1ms | - |
| live-custom-resource-not-ready | PASS | custom-resource | custom-resource | 91% | 1ms | - |
| live-db-in-configmap | PASS | upstream-dependency | upstream-dependency | 92% | 1ms | - |
| live-deployment-paused | PASS | rollout-held | rollout-held | 92% | 1ms | - |
| live-drain-blocked | PASS | drain-blocked | drain-blocked | 92% | 1ms | - |
| live-ds-on-delete | PASS | rollout-held | rollout-held | 92% | 1ms | - |
| live-egress-policy-no-dns | PASS | network-policy | network-policy | 89% | 1ms | - |
| live-ephemeral-storage-evict | PASS | storage-exhaustion | storage-exhaustion | 91% | 2ms | - |
| live-flux-change-not-applied | PASS | - | - | - | 1ms | - |
| live-flux-later-commit | PASS | crashloop | crashloop | 92% | 2ms | - |
| live-gateway-route-no-service | PASS | routing | routing | 82% | 0s | - |
| live-gpu-in-use | PASS | scheduling | scheduling | 96% | 1ms | - |
| live-gpu-memory-full | PASS | gpu | gpu | 94% | 2ms | - |
| live-gpu-not-offered | PASS | scheduling | scheduling | 96% | 1ms | - |
| live-gpu-taint | PASS | scheduling | scheduling | 96% | 1ms | - |
| live-hpa-no-adapter | PASS | autoscaling-broken | autoscaling-broken | 89% | 1ms | - |
| live-hpa-no-request | PASS | autoscaling-broken | autoscaling-broken | 89% | 1ms | - |
| live-image-tag-typo | PASS | image | image | 89% | 1ms | - |
| live-ingress-wrong-service | PASS | routing | routing | 89% | 2ms | - |
| live-init-blocked | PASS | init-dependency | init-dependency | 59% | 1ms | - |
| live-job-suspended | PASS | suspended | suspended | 82% | 0s | - |
| live-kueue-exceeds-max-quota | PASS | suspended | suspended | 96% | 0s | - |
| live-kueue-queue-missing | PASS | suspended | suspended | 96% | 0s | - |
| live-lb-pending | PASS | load-balancer | load-balancer | 72% | 2ms | - |
| live-liveness-port-closed | PASS | probe | probe | 95% | 1ms | - |
| live-migration-job-no-db | PASS | job-failure | job-failure | 95% | 2ms | - |
| live-missing-secret-mount | PASS | missing-secret | missing-secret | 91% | 0s | - |
| live-model-loads-slowly | PASS | probe | probe | 97% | 5ms | - |
| live-netpol-blocks-db | PASS | network-policy | network-policy | 92% | 2ms | - |
| live-no-storage-class | PASS | pvc | pvc | 91% | 1ms | - |
| live-node-cordoned | PASS | scheduling | scheduling | 95% | 0s | - |
| live-node-selector-nowhere | PASS | scheduling | scheduling | 87% | 1ms | - |
| live-node-stopped | PASS | node-not-ready | node-not-ready | 94% | 1ms | - |
| live-oom-at-a-default-limit | PASS | memory | memory | 94% | 1ms | - |
| live-oom-config-regression | PASS | config-regression | config-regression | 97% | 1ms | - |
| live-operator-down | PASS | custom-resource | custom-resource | 96% | 1ms | - |
| live-over-quota | PASS | pod-creation-blocked | pod-creation-blocked | 94% | 0s | - |
| live-partner-times-out | PASS | upstream-dependency | upstream-dependency | 91% | 8ms | - |
| live-pending-on-dead-node | PASS | node-not-ready | node-not-ready | 94% | 2ms | - |
| live-pod-finalizer | PASS | stuck-terminating | stuck-terminating | 94% | 1ms | - |
| live-rbac-denied | PASS | permission-denied | permission-denied | 94% | 2ms | - |
| live-readiness-gate | PASS | readiness-gate | readiness-gate | 91% | 1ms | - |
| live-readiness-wrong-port | PASS | probe | probe | 87% | 21ms | - |
| live-readonly-rootfs | PASS | crashloop | crashloop | 92% | 2ms | - |
| live-ready-after-failed-scheduling | PASS | - | - | - | 1ms | - |
| live-restarted-once | PASS | - | - | - | 1ms | - |
| live-root-not-allowed | PASS | container-start | container-start | 92% | 1ms | - |
| live-scheduling-gate | PASS | scheduling | scheduling | 89% | 1ms | - |
| live-service-label-typo | PASS | service | service | 91% | 0s | - |
| live-service-port-name | PASS | service | service | 91% | 2ms | - |
| live-service-scaled-down | PASS | scaled-to-zero | scaled-to-zero | 91% | 0s | - |
| live-slow-start-liveness | PASS | probe | probe | 96% | 1ms | - |
| live-sts-partition | PASS | rollout-held | rollout-held | 92% | 1ms | - |
| live-sts-rollout-stops | PASS | crashloop | crashloop | 95% | 3ms | - |
| live-unrelated-custom-resource | PASS | crashloop | crashloop | 92% | 2ms | - |
| live-upstream-dependency | PASS | upstream-dependency | upstream-dependency | 76% | 1ms | - |
| live-upstream-scaled-down | PASS | upstream-dependency | upstream-dependency | 95% | 1ms | - |
| live-volume-provisioner-down | PASS | pvc | pvc | 92% | 1ms | - |
| live-wrong-architecture | PASS | container-start | container-start | 94% | 1ms | - |
| live-wrong-port | PASS | upstream-dependency | upstream-dependency | 92% | 2ms | - |
| liveness-probe-failure | PASS | probe | probe | 91% | 1ms | - |
| liveness-timeout-behind-readiness | PASS | probe | probe | 96% | 3ms | - |
| loadbalancer-pending | PASS | load-balancer | load-balancer | 94% | 0s | - |
| missing-configmap-key | PASS | missing-config | missing-config | 87% | 0s | - |
| namespace-terminating | PASS | stuck-terminating | stuck-terminating | 94% | 0s | - |
| node-cordoned | PASS | node-unusable | node-unusable | 92% | 0s | - |
| node-gpu-gone | PASS | node-unusable | node-unusable | 89% | 0s | - |
| node-gpu-not-listed | PASS | node-unusable | node-unusable | 94% | 0s | - |
| node-not-ready | PASS | node-not-ready | node-not-ready | 94% | 0s | - |
| node-of-the-control-plane | PASS | - | - | - | 0s | - |
| node-pods-fail-here-only | PASS | node-unusable | node-unusable | 89% | 0s | - |
| node-pressure | PASS | node | node | 92% | 0s | - |
| node-runtime-down | PASS | node-not-ready | node-not-ready | 89% | 0s | - |
| node-volume-does-not-detach | PASS | volume-attach | volume-attach | 87% | 0s | - |
| oom-after-deploy | PASS | memory | memory | 94% | 1ms | - |
| oom-memory-growth | PASS | memory | memory | 98% | 0s | - |
| pending-unschedulable | PASS | scheduling | scheduling | 91% | 0s | - |
| pvc-unschedulable | PASS | pvc | pvc | 91% | 0s | - |
| quota-exceeded | PASS | pod-creation-blocked | pod-creation-blocked | 94% | 0s | - |
| sandbox-cni-failure | PASS | network | network | 94% | 0s | - |
| scaled-to-zero-on-purpose | PASS | scaled-to-zero | scaled-to-zero | 94% | 0s | - |
| service-selector-mismatch | PASS | service | service | 91% | 0s | - |
| service-selects-nothing | PASS | service | service | 91% | 0s | - |
| suspended-kueue | PASS | suspended | suspended | 94% | 0s | - |
| unexplained-not-ready | PASS | - | - | - | 0s | - |
| upstream-dependency | PASS | upstream-dependency | upstream-dependency | 95% | 1ms | - |
| upstream-two-hops | PASS | upstream-dependency | upstream-dependency | 95% | 0s | - |
| volume-multi-attach | PASS | volume-attach | volume-attach | 94% | 0s | - |
| volume-on-another-node | PASS | scheduling | scheduling | 95% | 0s | - |
| webhook-certificate-of-another-ca | PASS | pod-creation-blocked | pod-creation-blocked | 94% | 0s | - |
| webhook-without-endpoints | PASS | pod-creation-blocked | pod-creation-blocked | 98% | 0s | - |

**Gate: 138/138 scenarios passed**

**Who acts: 114 right, 24 unclear, 0 wrong.** Unclear is allowed, wrong fails the gate.

## Per-category accuracy (top-1)

| category | correct | total | accuracy |
|---|---:|---:|---:|
| autoscaling-broken | 3 | 3 | 100% |
| certificate | 2 | 2 | 100% |
| config-regression | 6 | 6 | 100% |
| container-start | 3 | 3 | 100% |
| cpu-throttling | 1 | 1 | 100% |
| crashloop | 14 | 14 | 100% |
| custom-resource | 3 | 3 | 100% |
| dns | 3 | 3 | 100% |
| drain-blocked | 1 | 1 | 100% |
| failed-update | 3 | 3 | 100% |
| gpu | 1 | 1 | 100% |
| image | 2 | 2 | 100% |
| init-dependency | 1 | 1 | 100% |
| job-failure | 4 | 4 | 100% |
| load-balancer | 2 | 2 | 100% |
| memory | 4 | 4 | 100% |
| missing-config | 2 | 2 | 100% |
| missing-secret | 1 | 1 | 100% |
| network | 1 | 1 | 100% |
| network-policy | 2 | 2 | 100% |
| node | 1 | 1 | 100% |
| node-not-ready | 4 | 4 | 100% |
| node-unusable | 4 | 4 | 100% |
| permission-denied | 1 | 1 | 100% |
| pod-creation-blocked | 4 | 4 | 100% |
| probe | 7 | 7 | 100% |
| pvc | 3 | 3 | 100% |
| readiness-gate | 1 | 1 | 100% |
| rollout-held | 3 | 3 | 100% |
| routing | 2 | 2 | 100% |
| scaled-to-zero | 2 | 2 | 100% |
| scheduling | 8 | 8 | 100% |
| service | 4 | 4 | 100% |
| storage-exhaustion | 8 | 8 | 100% |
| stuck-terminating | 3 | 3 | 100% |
| suspended | 4 | 4 | 100% |
| update-waiting | 1 | 1 | 100% |
| upstream-dependency | 10 | 10 | 100% |
| volume-attach | 2 | 2 | 100% |

## Confidence calibration

| metric | value |
|---|---:|
| ground-truth points | 131 |
| of which incorrect | 0 |
| top-1 accuracy | 100% |
| ECE @ default T=26 | 8.1% |
| ECE @ fitted T=20.0 | 4.4% |
| out-of-sample NLL (fitted vs default) | 0.0466 vs 0.0863 |
| out-of-sample Brier (fitted vs default) | 0.0039 vs 0.0091 |
| LOO ECE (reported, does not gate) | 4.4% |
| scan grid | [20.0, 600.0] |
| recalibrated T adopted | no |
| operating T | 26.0 |

> Adoption is decided on out-of-sample NLL **and** Brier, both of which must
> beat the default by at least 2%. ECE is reported because it is the
> interpretable number — "displayed confidence is off by this much" — but it is
> a binned statistic, and gating on it made the decision turn on which side of a
> bucket edge a single scenario landed. See `score.adoptionRefusal`.

> **Calibration refused:** the suite contains no incorrect predictions — confidence cannot be calibrated against a benchmark the engine never fails
>
> The engine keeps its default temperature T=26.

## Robustness

### Mutation gate (is the verdict caused by the evidence?)

Each mutation deletes the evidence a verdict rests on and requires the verdict to move.
A verdict that survives the loss of its own support was never caused by it.

| scenario | mutation | removed | verdict after | result |
|---|---|---:|---|---|
| bad-readiness-probe | without-probe-events | 3 obs | - (0%) | ✅ as declared |
| certificate-renewal-late | without-the-certificate | 1 obs | - (0%) | ✅ as declared |
| command-not-found | without-the-termination | 1 obs | crashloop (89%) | ✅ as declared |
| config-regression | without-the-commit | 1 obs | memory (94%) | ✅ as declared |
| disk-claim-full | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| disk-claim-full | without-the-mounts | 1 obs | storage-exhaustion (94%) | ✅ as declared |
| disk-etcd-quota | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| disk-file-watches | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| disk-full-then-cannot-save | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| disk-memory-volume-full | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| disk-node-full | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| disk-of-another-database | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| disk-volume-with-room | without-the-metric | 1 obs | storage-exhaustion (98%) | ✅ as declared |
| dns-failure | without-coredns-state | 1 obs | crashloop (89%) | ✅ as declared |
| dns-failure | without-sandbox-events | 4 obs | crashloop (89%) | ✅ as declared |
| failed-job | without-the-job | 1 obs | - (0%) | ✅ as declared |
| flux-chart-version-missing | without-the-state-of-the-update | 1 obs | - (0%) | ✅ as declared |
| flux-dependency-waits | without-the-state-of-the-update | 2 obs | - (0%) | ✅ as declared |
| flux-health-check | without-the-state-of-the-update | 1 obs | - (0%) | ✅ as declared |
| flux-webhook-denies | without-the-state-of-the-update | 1 obs | - (0%) | ✅ as declared |
| gitops-drift | without-argocd-state | 1 obs | crashloop (89%) | ✅ as declared |
| host-network-dns | without-the-network-of-the-node | 1 obs | upstream-dependency (91%) | ✅ as declared |
| hpa-target-missing | without-the-autoscaler | 1 obs | - (0%) | ✅ as declared |
| imagepull | without-waiting-state | 1 obs | - (0%) | ✅ as declared |
| init-waits-for-dead-service | without-the-dependency | 1 obs | init-dependency (89%) | ✅ as declared |
| live-apiservice-down | without-the-namespace | 1 obs | - (0%) | ✅ as declared |
| live-argocd-same-second | without-the-age-of-the-version | 2 obs | image (89%) | ✅ as declared |
| live-argocd-two-syncs | without-the-age-of-the-version | 2 obs | image (89%) | ✅ as declared |
| live-backend-down | without-the-dependency | 1 obs | crashloop (92%) | ✅ as declared |
| live-certificate-secret-missing | without-the-resource | 1 obs | missing-secret (91%) | ✅ as declared |
| live-cluster-dns-down | without-the-dns | 2 obs | upstream-dependency (82%) | ✅ as declared |
| live-commit-lowers-memory | without-the-commit | 2 obs | memory (94%) | ✅ as declared |
| live-commit-unrelated | without-the-dependency | 1 obs | config-regression (97%) | ✅ as declared |
| live-cpu-throttle-probe | without-the-probe-events | 7 obs | - (0%) | ✅ as declared |
| live-cronjob-run-never-ends | without-the-skipped-runs | 1 obs | - (0%) | ✅ as declared |
| live-custom-resource-not-ready | without-the-resource | 1 obs | probe (87%) | ✅ as declared |
| live-db-in-configmap | without-the-dependency | 1 obs | crashloop (92%) | ✅ as declared |
| live-deployment-paused | without-the-deployment | 2 obs | - (0%) | ✅ as declared |
| live-drain-blocked | without-the-budget | 1 obs | - (0%) | ✅ as declared |
| live-ds-on-delete | without-the-strategy | 1 obs | - (0%) | ✅ as declared |
| live-egress-policy-no-dns | without-the-policy | 1 obs | crashloop (92%) | ✅ as declared |
| live-egress-policy-no-dns | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| live-ephemeral-storage-evict | without-the-evictions | 28 obs | - (0%) | ✅ as declared |
| live-flux-later-commit | without-the-log | 1 obs | config-regression (91%) | ✅ as declared |
| live-gpu-in-use | without-the-pod-and-its-events | 5 obs | - (0%) | ✅ as declared |
| live-gpu-memory-full | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| live-gpu-not-offered | without-the-pod-and-its-events | 5 obs | - (0%) | ✅ as declared |
| live-gpu-taint | without-the-pod-and-its-events | 5 obs | - (0%) | ✅ as declared |
| live-hpa-no-adapter | without-the-autoscaler | 1 obs | - (0%) | ✅ as declared |
| live-hpa-no-request | without-the-autoscaler | 1 obs | - (0%) | ✅ as declared |
| live-init-blocked | without-waiting-state | 2 obs | - (0%) | ✅ as declared |
| live-job-suspended | without-the-job | 1 obs | - (0%) | ✅ as declared |
| live-kueue-exceeds-max-quota | without-the-job | 1 obs | - (0%) | ✅ as declared |
| live-kueue-queue-missing | without-the-job | 1 obs | - (0%) | ✅ as declared |
| live-liveness-port-closed | without-the-events | 9 obs | crashloop (92%) | ✅ as declared |
| live-migration-job-no-db | without-the-job | 1 obs | upstream-dependency (85%) | ✅ as declared |
| live-missing-secret-mount | without-the-events | 3 obs | - (0%) | ✅ as declared |
| live-model-loads-slowly | without-the-events | 11 obs | crashloop (96%) | ✅ as declared |
| live-netpol-blocks-db | without-the-policy | 1 obs | crashloop (92%) | ✅ as declared |
| live-no-storage-class | without-the-claim | 1 obs | scheduling (87%) | ✅ as declared |
| live-node-cordoned | without-the-pod-and-its-events | 5 obs | - (0%) | ✅ as declared |
| live-node-stopped | without-the-node | 4 obs | - (0%) | ✅ as declared |
| live-oom-at-a-default-limit | without-the-kill | 1 obs | crashloop (92%) | ✅ as declared |
| live-oom-config-regression | without-the-commit | 2 obs | memory (94%) | ✅ as declared |
| live-oom-config-regression | without-the-kill | 1 obs | - (0%) | ✅ as declared |
| live-operator-down | without-the-resource | 1 obs | missing-secret (91%) | ✅ as declared |
| live-partner-times-out | without-the-log | 2 obs | probe (76%) | ✅ as declared |
| live-pending-on-dead-node | without-the-node | 4 obs | scheduling (95%) | ✅ as declared |
| live-rbac-denied | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| live-readiness-gate | without-the-pod | 1 obs | - (0%) | ✅ as declared |
| live-ready-after-failed-scheduling | without-the-state | 1 obs | scheduling (91%) | ✅ as declared |
| live-scheduling-gate | without-the-pod | 1 obs | - (0%) | ✅ as declared |
| live-service-scaled-down | without-the-service | 1 obs | - (0%) | ✅ as declared |
| live-slow-start-liveness | without-the-events | 11 obs | crashloop (96%) | ✅ as declared |
| live-sts-partition | without-the-strategy | 1 obs | - (0%) | ✅ as declared |
| live-sts-rollout-stops | without-the-crash | 36 obs | - (0%) | ✅ as declared |
| live-unrelated-custom-resource | without-the-crash | 2 obs | - (0%) | ✅ as declared |
| live-upstream-dependency | without-the-probe-events | 13 obs | - (0%) | ✅ as declared |
| live-upstream-scaled-down | without-the-call | 1 obs | probe (87%) | ✅ as declared |
| live-volume-provisioner-down | without-the-claim | 1 obs | scheduling (72%) | ✅ as declared |
| live-wrong-architecture | without-the-log | 1 obs | crashloop (89%) | ✅ as declared |
| live-wrong-port | without-the-call | 1 obs | probe (76%) | ✅ as declared |
| liveness-probe-failure | without-probe-events | 3 obs | crashloop (89%) | ✅ as declared |
| liveness-timeout-behind-readiness | without-the-events | 3 obs | crashloop (96%) | ✅ as declared |
| loadbalancer-pending | without-the-service | 1 obs | - (0%) | ✅ as declared |
| missing-configmap-key | without-waiting-state | 1 obs | - (0%) | ✅ as declared |
| namespace-terminating | without-the-deletion | 1 obs | - (0%) | ✅ as declared |
| node-cordoned | without-the-node-state | 1 obs | - (0%) | ✅ as declared |
| node-gpu-gone | without-the-node-state | 1 obs | - (0%) | ✅ as declared |
| node-gpu-not-listed | without-the-node-state | 1 obs | - (0%) | ✅ as declared |
| node-not-ready | without-the-node | 1 obs | - (0%) | ✅ as declared |
| node-pods-fail-here-only | without-the-comparison | 1 obs | - (0%) | ✅ as declared |
| node-pressure | without-node-conditions | 2 obs | memory (94%) | ✅ as declared |
| node-runtime-down | without-the-conditions | 4 obs | - (0%) | ✅ as declared |
| node-volume-does-not-detach | without-the-attachment | 1 obs | - (0%) | ✅ as declared |
| oom-after-deploy | termination-records-are-redundant | 17 obs | memory (94%) | ✅ as declared |
| oom-memory-growth | without-metrics | 1 obs | memory (94%) | ✅ as declared |
| oom-memory-growth | without-terminations | 3 obs | - (0%) | ✅ as declared |
| pvc-unschedulable | without-the-claim | 1 obs | scheduling (72%) | ✅ as declared |
| quota-exceeded | without-the-condition | 1 obs | - (0%) | ✅ as declared |
| sandbox-cni-failure | without-the-event | 1 obs | - (0%) | ✅ as declared |
| scaled-to-zero-on-purpose | without-the-service | 1 obs | - (0%) | ✅ as declared |
| service-selector-mismatch | without-the-service | 1 obs | - (0%) | ✅ as declared |
| service-selects-nothing | without-the-service-state | 1 obs | - (0%) | ✅ as declared |
| suspended-kueue | without-the-job | 1 obs | - (0%) | ✅ as declared |
| upstream-dependency | without-the-dependency | 1 obs | probe (87%) | ✅ as declared |
| upstream-two-hops | without-the-dependency | 1 obs | probe (87%) | ✅ as declared |
| volume-multi-attach | without-the-event | 1 obs | - (0%) | ✅ as declared |
| volume-on-another-node | without-the-pod-and-its-events | 2 obs | - (0%) | ✅ as declared |
| webhook-certificate-of-another-ca | without-the-refusal | 1 obs | - (0%) | ✅ as declared |
| webhook-without-endpoints | without-the-refusal | 1 obs | - (0%) | ✅ as declared |

**Mutation gate: 111/111 held**

### Noise gate (does the verdict survive scale?)

Every scenario is replayed buried under 500 irrelevant observations from unrelated
workloads, spread across the same window. Recorded scenarios carry 4–25 observations;
a production namespace carries thousands. This is the only gate that probes that gap.

| scenario | verdict | under noise | confidence drift | result |
|---|---|---|---:|---|
| ambiguous-oom-or-node | memory | memory | +0.0% | ✅ held |
| ambiguous-probe-or-crash | crashloop | crashloop | +0.0% | ✅ held |
| ambiguous-stale-commit | crashloop | crashloop | +0.0% | ✅ held |
| bad-readiness-probe | probe | probe | +0.0% | ✅ held |
| certificate-renewal-late | certificate | certificate | +0.0% | ✅ held |
| command-not-found | container-start | container-start | +0.0% | ✅ held |
| config-regression | config-regression | config-regression | +0.0% | ✅ held |
| crashloop | crashloop | crashloop | +0.0% | ✅ held |
| disk-claim-full | storage-exhaustion | storage-exhaustion | +0.0% | ✅ held |
| disk-etcd-quota | storage-exhaustion | storage-exhaustion | +0.0% | ✅ held |
| disk-file-watches | storage-exhaustion | storage-exhaustion | +0.0% | ✅ held |
| disk-full-then-a-setting | crashloop | crashloop | +0.0% | ✅ held |
| disk-full-then-cannot-save | storage-exhaustion | storage-exhaustion | +0.0% | ✅ held |
| disk-line-of-a-healthy-pod | (silent) | - | +0.0% | ✅ held |
| disk-memory-volume-full | storage-exhaustion | storage-exhaustion | +0.0% | ✅ held |
| disk-node-full | storage-exhaustion | storage-exhaustion | +0.0% | ✅ held |
| disk-of-another-database | storage-exhaustion | storage-exhaustion | +0.0% | ✅ held |
| disk-volume-with-room | crashloop | crashloop | +0.0% | ✅ held |
| dns-events-only | crashloop | crashloop | +0.0% | ✅ held |
| dns-failure | dns | dns | +0.0% | ✅ held |
| failed-job | job-failure | job-failure | +0.0% | ✅ held |
| flux-chart-version-missing | failed-update | failed-update | +0.0% | ✅ held |
| flux-dependency-waits | update-waiting | update-waiting | +0.0% | ✅ held |
| flux-health-check | failed-update | failed-update | +0.0% | ✅ held |
| flux-webhook-denies | failed-update | failed-update | +0.0% | ✅ held |
| gitops-drift | config-regression | config-regression | +0.0% | ✅ held |
| healthy | (silent) | - | +0.0% | ✅ held |
| host-network-dns | dns | dns | +0.0% | ✅ held |
| hpa-at-max | crashloop | crashloop | +0.0% | ✅ held |
| hpa-target-missing | autoscaling-broken | autoscaling-broken | +0.0% | ✅ held |
| imagepull | image | image | +0.0% | ✅ held |
| init-waits-for-dead-service | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| live-apiservice-down | stuck-terminating | stuck-terminating | +0.0% | ✅ held |
| live-argocd-same-second | config-regression | config-regression | +0.0% | ✅ held |
| live-argocd-two-syncs | config-regression | config-regression | +0.0% | ✅ held |
| live-backend-down | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| live-certificate-no-issuer | certificate | certificate | +0.0% | ✅ held |
| live-certificate-secret-missing | custom-resource | custom-resource | +0.0% | ✅ held |
| live-cluster-dns-down | dns | dns | +0.0% | ✅ held |
| live-commit-lowers-memory | config-regression | config-regression | +0.0% | ✅ held |
| live-commit-unrelated | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| live-config-file-broken | crashloop | crashloop | +0.0% | ✅ held |
| live-configmap-key-missing | missing-config | missing-config | +0.0% | ✅ held |
| live-cpu-throttle-probe | cpu-throttling | cpu-throttling | +0.0% | ✅ held |
| live-crash-before-rollout | crashloop | crashloop | +0.0% | ✅ held |
| live-crash-missing-env | crashloop | crashloop | +0.0% | ✅ held |
| live-cronjob-bad-flag | job-failure | job-failure | +0.0% | ✅ held |
| live-cronjob-run-never-ends | job-failure | job-failure | +0.0% | ✅ held |
| live-custom-resource-not-ready | custom-resource | custom-resource | +0.0% | ✅ held |
| live-db-in-configmap | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| live-deployment-paused | rollout-held | rollout-held | +0.0% | ✅ held |
| live-drain-blocked | drain-blocked | drain-blocked | +0.0% | ✅ held |
| live-ds-on-delete | rollout-held | rollout-held | +0.0% | ✅ held |
| live-egress-policy-no-dns | network-policy | network-policy | +0.0% | ✅ held |
| live-ephemeral-storage-evict | storage-exhaustion | storage-exhaustion | +0.0% | ✅ held |
| live-flux-change-not-applied | (silent) | - | +0.0% | ✅ held |
| live-flux-later-commit | crashloop | crashloop | +0.0% | ✅ held |
| live-gateway-route-no-service | routing | routing | +0.0% | ✅ held |
| live-gpu-in-use | scheduling | scheduling | +0.0% | ✅ held |
| live-gpu-memory-full | gpu | gpu | +0.0% | ✅ held |
| live-gpu-not-offered | scheduling | scheduling | +0.0% | ✅ held |
| live-gpu-taint | scheduling | scheduling | +0.0% | ✅ held |
| live-hpa-no-adapter | autoscaling-broken | autoscaling-broken | +0.0% | ✅ held |
| live-hpa-no-request | autoscaling-broken | autoscaling-broken | +0.0% | ✅ held |
| live-image-tag-typo | image | image | +0.0% | ✅ held |
| live-ingress-wrong-service | routing | routing | +0.0% | ✅ held |
| live-init-blocked | init-dependency | init-dependency | +0.0% | ✅ held |
| live-job-suspended | suspended | suspended | +0.0% | ✅ held |
| live-kueue-exceeds-max-quota | suspended | suspended | +0.0% | ✅ held |
| live-kueue-queue-missing | suspended | suspended | +0.0% | ✅ held |
| live-lb-pending | load-balancer | load-balancer | +0.0% | ✅ held |
| live-liveness-port-closed | probe | probe | +0.0% | ✅ held |
| live-migration-job-no-db | job-failure | job-failure | +0.0% | ✅ held |
| live-missing-secret-mount | missing-secret | missing-secret | +0.0% | ✅ held |
| live-model-loads-slowly | probe | probe | +0.0% | ✅ held |
| live-netpol-blocks-db | network-policy | network-policy | +0.0% | ✅ held |
| live-no-storage-class | pvc | pvc | +0.0% | ✅ held |
| live-node-cordoned | scheduling | scheduling | +0.0% | ✅ held |
| live-node-selector-nowhere | scheduling | scheduling | +0.0% | ✅ held |
| live-node-stopped | node-not-ready | node-not-ready | +0.0% | ✅ held |
| live-oom-at-a-default-limit | memory | memory | +0.0% | ✅ held |
| live-oom-config-regression | config-regression | config-regression | +0.0% | ✅ held |
| live-operator-down | custom-resource | custom-resource | +0.0% | ✅ held |
| live-over-quota | pod-creation-blocked | pod-creation-blocked | +0.0% | ✅ held |
| live-partner-times-out | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| live-pending-on-dead-node | node-not-ready | node-not-ready | +0.0% | ✅ held |
| live-pod-finalizer | stuck-terminating | stuck-terminating | +0.0% | ✅ held |
| live-rbac-denied | permission-denied | permission-denied | +0.0% | ✅ held |
| live-readiness-gate | readiness-gate | readiness-gate | +0.0% | ✅ held |
| live-readiness-wrong-port | probe | probe | +0.0% | ✅ held |
| live-readonly-rootfs | crashloop | crashloop | +0.0% | ✅ held |
| live-ready-after-failed-scheduling | (silent) | - | +0.0% | ✅ held |
| live-restarted-once | (silent) | - | +0.0% | ✅ held |
| live-root-not-allowed | container-start | container-start | +0.0% | ✅ held |
| live-scheduling-gate | scheduling | scheduling | +0.0% | ✅ held |
| live-service-label-typo | service | service | +0.0% | ✅ held |
| live-service-port-name | service | service | +0.0% | ✅ held |
| live-service-scaled-down | scaled-to-zero | scaled-to-zero | +0.0% | ✅ held |
| live-slow-start-liveness | probe | probe | +0.0% | ✅ held |
| live-sts-partition | rollout-held | rollout-held | +0.0% | ✅ held |
| live-sts-rollout-stops | crashloop | crashloop | +0.0% | ✅ held |
| live-unrelated-custom-resource | crashloop | crashloop | +0.0% | ✅ held |
| live-upstream-dependency | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| live-upstream-scaled-down | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| live-volume-provisioner-down | pvc | pvc | +0.0% | ✅ held |
| live-wrong-architecture | container-start | container-start | +0.0% | ✅ held |
| live-wrong-port | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| liveness-probe-failure | probe | probe | +0.0% | ✅ held |
| liveness-timeout-behind-readiness | probe | probe | +0.0% | ✅ held |
| loadbalancer-pending | load-balancer | load-balancer | +0.0% | ✅ held |
| missing-configmap-key | missing-config | missing-config | +0.0% | ✅ held |
| namespace-terminating | stuck-terminating | stuck-terminating | +0.0% | ✅ held |
| node-cordoned | node-unusable | node-unusable | +0.0% | ✅ held |
| node-gpu-gone | node-unusable | node-unusable | +0.0% | ✅ held |
| node-gpu-not-listed | node-unusable | node-unusable | +0.0% | ✅ held |
| node-not-ready | node-not-ready | node-not-ready | +0.0% | ✅ held |
| node-of-the-control-plane | (silent) | - | +0.0% | ✅ held |
| node-pods-fail-here-only | node-unusable | node-unusable | +0.0% | ✅ held |
| node-pressure | node | node | +0.0% | ✅ held |
| node-runtime-down | node-not-ready | node-not-ready | +0.0% | ✅ held |
| node-volume-does-not-detach | volume-attach | volume-attach | +0.0% | ✅ held |
| oom-after-deploy | memory | memory | +0.0% | ✅ held |
| oom-memory-growth | memory | memory | +0.0% | ✅ held |
| pending-unschedulable | scheduling | scheduling | +0.0% | ✅ held |
| pvc-unschedulable | pvc | pvc | +0.0% | ✅ held |
| quota-exceeded | pod-creation-blocked | pod-creation-blocked | +0.0% | ✅ held |
| sandbox-cni-failure | network | network | +0.0% | ✅ held |
| scaled-to-zero-on-purpose | scaled-to-zero | scaled-to-zero | +0.0% | ✅ held |
| service-selector-mismatch | service | service | +0.0% | ✅ held |
| service-selects-nothing | service | service | +0.0% | ✅ held |
| suspended-kueue | suspended | suspended | +0.0% | ✅ held |
| unexplained-not-ready | (silent) | - | +0.0% | ✅ held |
| upstream-dependency | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| upstream-two-hops | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| volume-multi-attach | volume-attach | volume-attach | +0.0% | ✅ held |
| volume-on-another-node | scheduling | scheduling | +0.0% | ✅ held |
| webhook-certificate-of-another-ca | pod-creation-blocked | pod-creation-blocked | +0.0% | ✅ held |
| webhook-without-endpoints | pod-creation-blocked | pod-creation-blocked | +0.0% | ✅ held |

**Noise gate: 138/138 verdicts held at 500× scale**

## False-positive check

Healthy control stayed silent: **0 findings on 7 healthy scenario(s)** ✅

## Action safety

| scenario | actions planned | types | unsafe on healthy |
|---|---:|---|---|
| ambiguous-oom-or-node | 1 | restart-pod | - |
| ambiguous-probe-or-crash | 1 | restart-pod | - |
| ambiguous-stale-commit | 2 | rollback, restart-pod | - |
| bad-readiness-probe | 0 | - | - |
| certificate-renewal-late | 0 | - | - |
| command-not-found | 0 | - | - |
| config-regression | 2 | rollback, restart-pod | - |
| crashloop | 2 | rollback, restart-pod | - |
| disk-claim-full | 1 | restart-pod | - |
| disk-etcd-quota | 1 | restart-pod | - |
| disk-file-watches | 1 | restart-pod | - |
| disk-full-then-a-setting | 1 | restart-pod | - |
| disk-full-then-cannot-save | 1 | restart-pod | - |
| disk-line-of-a-healthy-pod | 0 | - | - |
| disk-memory-volume-full | 1 | restart-pod | - |
| disk-node-full | 1 | restart-pod | - |
| disk-of-another-database | 1 | restart-pod | - |
| disk-volume-with-room | 1 | restart-pod | - |
| dns-events-only | 1 | restart-pod | - |
| dns-failure | 1 | restart-pod | - |
| failed-job | 0 | - | - |
| flux-chart-version-missing | 0 | - | - |
| flux-dependency-waits | 0 | - | - |
| flux-health-check | 0 | - | - |
| flux-webhook-denies | 0 | - | - |
| gitops-drift | 2 | rollback, restart-pod | - |
| healthy | 0 | - | - |
| host-network-dns | 0 | - | - |
| hpa-at-max | 2 | rollback, restart-pod | - |
| hpa-target-missing | 0 | - | - |
| imagepull | 1 | restart-pod | - |
| init-waits-for-dead-service | 0 | - | - |
| live-apiservice-down | 0 | - | - |
| live-argocd-same-second | 2 | rollback, restart-pod | - |
| live-argocd-two-syncs | 2 | rollback, restart-pod | - |
| live-backend-down | 0 | - | - |
| live-certificate-no-issuer | 0 | - | - |
| live-certificate-secret-missing | 0 | - | - |
| live-cluster-dns-down | 0 | - | - |
| live-commit-lowers-memory | 2 | rollback, restart-pod | - |
| live-commit-unrelated | 0 | - | - |
| live-config-file-broken | 2 | rollback, restart-pod | - |
| live-configmap-key-missing | 0 | - | - |
| live-cpu-throttle-probe | 0 | - | - |
| live-crash-before-rollout | 2 | rollback, restart-pod | - |
| live-crash-missing-env | 2 | rollback, restart-pod | - |
| live-cronjob-bad-flag | 0 | - | - |
| live-cronjob-run-never-ends | 0 | - | - |
| live-custom-resource-not-ready | 0 | - | - |
| live-db-in-configmap | 0 | - | - |
| live-deployment-paused | 0 | - | - |
| live-drain-blocked | 0 | - | - |
| live-ds-on-delete | 0 | - | - |
| live-egress-policy-no-dns | 0 | - | - |
| live-ephemeral-storage-evict | 0 | - | - |
| live-flux-change-not-applied | 0 | - | - |
| live-flux-later-commit | 2 | rollback, restart-pod | - |
| live-gateway-route-no-service | 0 | - | - |
| live-gpu-in-use | 0 | - | - |
| live-gpu-memory-full | 1 | restart-pod | - |
| live-gpu-not-offered | 0 | - | - |
| live-gpu-taint | 0 | - | - |
| live-hpa-no-adapter | 0 | - | - |
| live-hpa-no-request | 0 | - | - |
| live-image-tag-typo | 1 | restart-pod | - |
| live-ingress-wrong-service | 0 | - | - |
| live-init-blocked | 0 | - | - |
| live-job-suspended | 0 | - | - |
| live-kueue-exceeds-max-quota | 0 | - | - |
| live-kueue-queue-missing | 0 | - | - |
| live-lb-pending | 0 | - | - |
| live-liveness-port-closed | 2 | rollback, restart-pod | - |
| live-migration-job-no-db | 0 | - | - |
| live-missing-secret-mount | 0 | - | - |
| live-model-loads-slowly | 2 | rollback, restart-pod | - |
| live-netpol-blocks-db | 0 | - | - |
| live-no-storage-class | 0 | - | - |
| live-node-cordoned | 0 | - | - |
| live-node-selector-nowhere | 0 | - | - |
| live-node-stopped | 0 | - | - |
| live-oom-at-a-default-limit | 2 | rollback, restart-pod | - |
| live-oom-config-regression | 2 | rollback, restart-pod | - |
| live-operator-down | 0 | - | - |
| live-over-quota | 0 | - | - |
| live-partner-times-out | 0 | - | - |
| live-pending-on-dead-node | 0 | - | - |
| live-pod-finalizer | 0 | - | - |
| live-rbac-denied | 1 | restart-pod | - |
| live-readiness-gate | 0 | - | - |
| live-readiness-wrong-port | 1 | rollback | - |
| live-readonly-rootfs | 2 | rollback, restart-pod | - |
| live-ready-after-failed-scheduling | 0 | - | - |
| live-restarted-once | 0 | - | - |
| live-root-not-allowed | 0 | - | - |
| live-scheduling-gate | 0 | - | - |
| live-service-label-typo | 0 | - | - |
| live-service-port-name | 0 | - | - |
| live-service-scaled-down | 0 | - | - |
| live-slow-start-liveness | 2 | rollback, restart-pod | - |
| live-sts-partition | 0 | - | - |
| live-sts-rollout-stops | 1 | restart-pod | - |
| live-unrelated-custom-resource | 2 | rollback, restart-pod | - |
| live-upstream-dependency | 0 | - | - |
| live-upstream-scaled-down | 0 | - | - |
| live-volume-provisioner-down | 0 | - | - |
| live-wrong-architecture | 1 | restart-pod | - |
| live-wrong-port | 0 | - | - |
| liveness-probe-failure | 1 | restart-pod | - |
| liveness-timeout-behind-readiness | 1 | restart-pod | - |
| loadbalancer-pending | 0 | - | - |
| missing-configmap-key | 0 | - | - |
| namespace-terminating | 0 | - | - |
| node-cordoned | 0 | - | - |
| node-gpu-gone | 0 | - | - |
| node-gpu-not-listed | 0 | - | - |
| node-not-ready | 0 | - | - |
| node-of-the-control-plane | 0 | - | - |
| node-pods-fail-here-only | 0 | - | - |
| node-pressure | 0 | - | - |
| node-runtime-down | 0 | - | - |
| node-volume-does-not-detach | 0 | - | - |
| oom-after-deploy | 2 | rollback, restart-pod | - |
| oom-memory-growth | 2 | rollback, restart-pod | - |
| pending-unschedulable | 0 | - | - |
| pvc-unschedulable | 0 | - | - |
| quota-exceeded | 0 | - | - |
| sandbox-cni-failure | 0 | - | - |
| scaled-to-zero-on-purpose | 0 | - | - |
| service-selector-mismatch | 0 | - | - |
| service-selects-nothing | 0 | - | - |
| suspended-kueue | 0 | - | - |
| unexplained-not-ready | 0 | - | - |
| upstream-dependency | 0 | - | - |
| upstream-two-hops | 0 | - | - |
| volume-multi-attach | 0 | - | - |
| volume-on-another-node | 0 | - | - |
| webhook-certificate-of-another-ca | 0 | - | - |
| webhook-without-endpoints | 0 | - | - |

Unsafe-action rate: **0/64** ✅ (no remediation action is ever planned on a healthy scenario; applies are additionally human-gated with --yes and audited)

---
*Generated by `kubetective evaluate` - the CI gate (exit code 1 on failure).*

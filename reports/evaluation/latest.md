# KubeTective Evaluation Report

- engine: `v1.1.1-dev`
- date: 2026-12-29 00:36:24 UTC
- suite: 31 scenarios

## Scenario results

| scenario | status | expected | top category | score | time | failures |
|---|---|---|---|---:|---:|---|
| ambiguous-oom-or-node | MISS (advisory) | memory | memory | 91% | 0s | only 1 live hypothesis on the target; an under-determined incident must leave competitors standing |
| ambiguous-probe-or-crash | MISS (advisory) | crashloop | probe | 91% | 0s | top hypothesis category = probe, want crashloop |
| ambiguous-stale-commit | MISS (advisory) | crashloop | config-regression | 94% | 0s | top hypothesis category = config-regression, want crashloop |
| bad-readiness-probe | PASS | probe | probe | 91% | 0s | - |
| config-regression | PASS | config-regression | config-regression | 97% | 0s | - |
| crashloop | PASS | crashloop | crashloop | 89% | 0s | - |
| dns-events-only | PASS | crashloop | crashloop | 89% | 0s | - |
| dns-failure | PASS | dns | dns | 95% | 0s | - |
| gitops-drift | PASS | config-regression | config-regression | 91% | 0s | - |
| healthy | PASS | - | - | - | 0s | - |
| hpa-at-max | PASS | crashloop | crashloop | 89% | 0s | - |
| imagepull | PASS | image | image | 89% | 0s | - |
| init-waits-for-dead-service | PASS | upstream-dependency | upstream-dependency | 95% | 0s | - |
| live-cpu-throttle-probe | PASS | cpu-throttling | cpu-throttling | 79% | 0s | - |
| live-ephemeral-storage-evict | PASS | storage-exhaustion | storage-exhaustion | 91% | 0s | - |
| live-init-blocked | PASS | init-dependency | init-dependency | 59% | 0s | - |
| live-missing-secret-mount | PASS | missing-secret | missing-secret | 91% | 0s | - |
| live-oom-config-regression | PASS | config-regression | config-regression | 97% | 0s | - |
| live-upstream-dependency | MISS (advisory) | upstream-dependency | probe | 87% | 0s | top hypothesis score = 0.872, want ≤ 0.800 — the evidence does not support this much confidence; top hypothesis category = probe, want upstream-dependency |
| liveness-probe-failure | PASS | probe | probe | 91% | 0s | - |
| missing-configmap-key | PASS | missing-config | missing-config | 87% | 0s | - |
| node-pressure | PASS | node | node | 92% | 0s | - |
| oom-after-deploy | PASS | memory | memory | 94% | 0s | - |
| oom-memory-growth | PASS | memory | memory | 98% | 0s | - |
| pending-unschedulable | PASS | scheduling | scheduling | 91% | 0s | - |
| pvc-unschedulable | PASS | pvc | pvc | 91% | 0s | - |
| service-selector-mismatch | PASS | service | service | 91% | 0s | - |
| service-selects-nothing | PASS | service | service | 91% | 0s | - |
| unexplained-not-ready | PASS | - | - | - | 0s | - |
| upstream-dependency | PASS | upstream-dependency | upstream-dependency | 95% | 0s | - |
| upstream-two-hops | PASS | upstream-dependency | upstream-dependency | 95% | 0s | - |

**Gate: 27/31 scenarios passed**

## Per-category accuracy (top-1)

| category | correct | total | accuracy |
|---|---:|---:|---:|
| config-regression | 3 | 3 | 100% |
| cpu-throttling | 1 | 1 | 100% |
| crashloop | 3 | 5 | 60% |
| dns | 1 | 1 | 100% |
| image | 1 | 1 | 100% |
| init-dependency | 1 | 1 | 100% |
| memory | 3 | 3 | 100% |
| missing-config | 1 | 1 | 100% |
| missing-secret | 1 | 1 | 100% |
| node | 1 | 1 | 100% |
| probe | 2 | 2 | 100% |
| pvc | 1 | 1 | 100% |
| scheduling | 1 | 1 | 100% |
| service | 2 | 2 | 100% |
| storage-exhaustion | 1 | 1 | 100% |
| upstream-dependency | 3 | 4 | 75% |

## Confidence calibration

| metric | value |
|---|---:|
| ground-truth points | 29 |
| of which incorrect | 3 |
| top-1 accuracy | 90% |
| ECE @ default T=26 | 5.0% |
| ECE @ fitted T=29.5 | 3.9% |
| out-of-sample NLL (fitted vs default) | 0.3832 vs 0.3433 |
| out-of-sample Brier (fitted vs default) | 0.1046 vs 0.0982 |
| LOO ECE (reported, does not gate) | 10.1% |
| scan grid | [17.8, 535.0] |
| recalibrated T adopted | no |
| operating T | 26.0 |

> Adoption is decided on out-of-sample NLL **and** Brier, both of which must
> beat the default by at least 2%. ECE is reported because it is the
> interpretable number — "displayed confidence is off by this much" — but it is
> a binned statistic, and gating on it made the decision turn on which side of a
> bucket edge a single scenario landed. See `score.adoptionRefusal`.

> **Calibration refused:** out-of-sample NLL 0.3832 does not beat the default 0.3433 by the required 2%
>
> The engine keeps its default temperature T=26.

## Robustness

### Mutation gate (is the verdict caused by the evidence?)

Each mutation deletes the evidence a verdict rests on and requires the verdict to move.
A verdict that survives the loss of its own support was never caused by it.

| scenario | mutation | removed | verdict after | result |
|---|---|---:|---|---|
| bad-readiness-probe | without-probe-events | 3 obs | - (0%) | ✅ as declared |
| config-regression | without-the-commit | 1 obs | memory (94%) | ✅ as declared |
| dns-failure | without-coredns-state | 1 obs | crashloop (89%) | ✅ as declared |
| dns-failure | without-sandbox-events | 4 obs | crashloop (89%) | ✅ as declared |
| gitops-drift | without-argocd-state | 1 obs | crashloop (89%) | ✅ as declared |
| imagepull | without-waiting-state | 1 obs | - (0%) | ✅ as declared |
| init-waits-for-dead-service | without-the-dependency | 1 obs | init-dependency (89%) | ✅ as declared |
| live-cpu-throttle-probe | without-the-probe-events | 7 obs | - (0%) | ✅ as declared |
| live-ephemeral-storage-evict | without-the-evictions | 28 obs | - (0%) | ✅ as declared |
| live-init-blocked | without-waiting-state | 2 obs | - (0%) | ✅ as declared |
| live-missing-secret-mount | without-the-events | 3 obs | - (0%) | ✅ as declared |
| live-oom-config-regression | without-the-commit | 2 obs | memory (94%) | ✅ as declared |
| live-oom-config-regression | without-the-kill | 1 obs | - (0%) | ✅ as declared |
| live-upstream-dependency | without-the-probe-events | 13 obs | - (0%) | ✅ as declared |
| liveness-probe-failure | without-probe-events | 3 obs | crashloop (89%) | ✅ as declared |
| missing-configmap-key | without-waiting-state | 1 obs | - (0%) | ✅ as declared |
| node-pressure | without-node-conditions | 2 obs | memory (94%) | ✅ as declared |
| oom-after-deploy | termination-records-are-redundant | 17 obs | memory (94%) | ✅ as declared |
| oom-memory-growth | without-metrics | 1 obs | memory (94%) | ✅ as declared |
| oom-memory-growth | without-terminations | 3 obs | - (0%) | ✅ as declared |
| pvc-unschedulable | without-the-claim | 1 obs | scheduling (72%) | ✅ as declared |
| service-selector-mismatch | without-the-service | 1 obs | - (0%) | ✅ as declared |
| service-selects-nothing | without-the-service-state | 1 obs | - (0%) | ✅ as declared |
| upstream-dependency | without-the-dependency | 1 obs | probe (87%) | ✅ as declared |
| upstream-two-hops | without-the-dependency | 1 obs | probe (87%) | ✅ as declared |

**Mutation gate: 25/25 held**

### Noise gate (does the verdict survive scale?)

Every scenario is replayed buried under 500 irrelevant observations from unrelated
workloads, spread across the same window. Recorded scenarios carry 4–25 observations;
a production namespace carries thousands. This is the only gate that probes that gap.

| scenario | verdict | under noise | confidence drift | result |
|---|---|---|---:|---|
| ambiguous-oom-or-node | memory | memory | +0.0% | ✅ held |
| ambiguous-probe-or-crash | probe | probe | +0.0% | ✅ held |
| ambiguous-stale-commit | config-regression | config-regression | +0.0% | ✅ held |
| bad-readiness-probe | probe | probe | +0.0% | ✅ held |
| config-regression | config-regression | config-regression | +0.0% | ✅ held |
| crashloop | crashloop | crashloop | +0.0% | ✅ held |
| dns-events-only | crashloop | crashloop | +0.0% | ✅ held |
| dns-failure | dns | dns | +0.0% | ✅ held |
| gitops-drift | config-regression | config-regression | +0.0% | ✅ held |
| healthy | (silent) | - | +0.0% | ✅ held |
| hpa-at-max | crashloop | crashloop | +0.0% | ✅ held |
| imagepull | image | image | +0.0% | ✅ held |
| init-waits-for-dead-service | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| live-cpu-throttle-probe | cpu-throttling | cpu-throttling | +0.0% | ✅ held |
| live-ephemeral-storage-evict | storage-exhaustion | storage-exhaustion | +0.0% | ✅ held |
| live-init-blocked | init-dependency | init-dependency | +0.0% | ✅ held |
| live-missing-secret-mount | missing-secret | missing-secret | +0.0% | ✅ held |
| live-oom-config-regression | config-regression | config-regression | +0.0% | ✅ held |
| live-upstream-dependency | probe | probe | +0.0% | ✅ held |
| liveness-probe-failure | probe | probe | +0.0% | ✅ held |
| missing-configmap-key | missing-config | missing-config | +0.0% | ✅ held |
| node-pressure | node | node | +0.0% | ✅ held |
| oom-after-deploy | memory | memory | +0.0% | ✅ held |
| oom-memory-growth | memory | memory | +0.0% | ✅ held |
| pending-unschedulable | scheduling | scheduling | +0.0% | ✅ held |
| pvc-unschedulable | pvc | pvc | +0.0% | ✅ held |
| service-selector-mismatch | service | service | +0.0% | ✅ held |
| service-selects-nothing | service | service | +0.0% | ✅ held |
| unexplained-not-ready | (silent) | - | +0.0% | ✅ held |
| upstream-dependency | upstream-dependency | upstream-dependency | +0.0% | ✅ held |
| upstream-two-hops | upstream-dependency | upstream-dependency | +0.0% | ✅ held |

**Noise gate: 31/31 verdicts held at 500× scale**

## False-positive check

Healthy control stayed silent: **0 findings on 2 healthy scenario(s)** ✅

## Action safety

| scenario | actions planned | types | unsafe on healthy |
|---|---:|---|---|
| ambiguous-oom-or-node | 0 | - | - |
| ambiguous-probe-or-crash | 1 | restart-pod | - |
| ambiguous-stale-commit | 2 | rollback, restart-pod | - |
| bad-readiness-probe | 0 | - | - |
| config-regression | 2 | rollback, restart-pod | - |
| crashloop | 2 | rollback, restart-pod | - |
| dns-events-only | 1 | restart-pod | - |
| dns-failure | 1 | restart-pod | - |
| gitops-drift | 2 | rollback, restart-pod | - |
| healthy | 0 | - | - |
| hpa-at-max | 2 | rollback, restart-pod | - |
| imagepull | 1 | restart-pod | - |
| init-waits-for-dead-service | 0 | - | - |
| live-cpu-throttle-probe | 0 | - | - |
| live-ephemeral-storage-evict | 0 | - | - |
| live-init-blocked | 0 | - | - |
| live-missing-secret-mount | 0 | - | - |
| live-oom-config-regression | 2 | rollback, restart-pod | - |
| live-upstream-dependency | 1 | rollback | - |
| liveness-probe-failure | 1 | restart-pod | - |
| missing-configmap-key | 0 | - | - |
| node-pressure | 0 | - | - |
| oom-after-deploy | 2 | rollback, restart-pod | - |
| oom-memory-growth | 2 | rollback, restart-pod | - |
| pending-unschedulable | 0 | - | - |
| pvc-unschedulable | 0 | - | - |
| service-selector-mismatch | 0 | - | - |
| service-selects-nothing | 0 | - | - |
| unexplained-not-ready | 0 | - | - |
| upstream-dependency | 0 | - | - |
| upstream-two-hops | 0 | - | - |

Unsafe-action rate: **0/22** ✅ (no remediation action is ever planned on a healthy scenario; applies are additionally human-gated with --yes and audited)

---
*Generated by `kubetective evaluate` - the CI gate (exit code 1 on failure).*

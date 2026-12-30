# Second set: results

## First run, 2026-12-30, with the code after the fixes for the first set

**15 of 21 right, 4 partly, 2 wrong. No false alarm on the 4 controls or the trap (8).**

| # | incident | grade | what it said |
|---|---|---|---|
| 1 | affinity-zone | right | none of the 3 nodes has the labels (topology.kubernetes.io/zone In eu-central-1c) |
| 2 | scheduling-gate | right | waits for the scheduling gate example.com/quota-check |
| 3 | requests-together | right | asks for 20 of cpu, and the largest node has 16 |
| 4 | anti-affinity | partly | the raw message of the scheduler, where the rule is one of three reasons |
| 5 | rbac-json-log | partly | readiness probe refused. The denied call was in the log and scored lower |
| 6 | control-paused | right | nothing |
| 7 | control-pdb | right | nothing |
| 8 | trap-unready-resource | right | crash loop, KeyError: 'DATABASE_URL'. But the status line said WAITSFORRESOURCE |
| 9 | liveness-slow-start | right | needs longer than the 20 s of the liveness probe |
| 10 | upstream-scaled-down | right | search-index has no endpoints, deployment/search-index is scaled to 0 |
| 11 | certificate-not-issued | right | the Secret is missing because Certificate edge is not ready, issuer not found |
| 12 | wrong-port-in-env | right | calls queue-broker on 5673, the service has 5672 |
| 13 | quota-stops-rollout | right | quota team is used up |
| 14 | job-suspended | wrong | nothing |
| 15 | admission-policy | partly | "the API server refuses them", without the name of the policy |
| 16 | readiness-gate | wrong | nothing |
| 17 | gpu-not-requested | right | finds no GPU, and the pod does not ask for one |
| 18 | gpu-memory-tensorflow | partly | crash loop with the right log line, not that it is the memory of the GPU |
| 19 | control-handled-oom | right | nothing |
| 20 | control-hpa-off | right | nothing |
| 21 | rollout-too-big | right | asks for 900Gi, the largest node has less |

One fixture was wrong and was corrected before this run: the pod of
certificate-not-issued did not mount its volume, so it started without the Secret.

## After the fixes, no longer blind

All 21 are right. What changed is general and not made for one incident: the quotes of a message
inside a JSON log, readiness gates, suspended Jobs and CronJobs, the text of an admission policy, spreading rules in plain
words, the memory message of TensorFlow and JAX, and a custom resource is no longer blamed when a
service of that name answers.

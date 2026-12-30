# Second set for v1.6: the right answers

Written and committed before KubeTective saw any of these incidents. The code
under test was changed after the first set, so the first set no longer says how
good it is on new incidents. This one does. The author knows the analyzers, so
it holds traps for them: things that look like one of the new causes and are not.

The rules for grading are those of [the first set](../answers.md).

| # | incident | target | the real cause |
|---|---|---|---|
| 1 | affinity-zone | deployment/ranker -n c-zone | no node is in the zone eu-central-1c that the node affinity asks for |
| 2 | scheduling-gate | deployment/batcher -n c-gated | the pod waits for the scheduling gate example.com/quota-check |
| 3 | requests-together | deployment/encoder -n c-sum | the two containers ask for 20 CPUs together, more than any node has |
| 4 | anti-affinity | deployment/cache -n c-spread | the anti-affinity wants one pod per node, and there are not enough free nodes |
| 5 | rbac-json-log | deployment/sync -n c-json | the ServiceAccount may not watch ingresses in the whole cluster (missing RBAC) |
| 6 | control-paused | deployment/front -n c-pausedok | nothing is wrong (paused, but nothing waits to be rolled out) |
| 7 | control-pdb | deployment/single -n c-pdbok | nothing is wrong (the budget has no room, but nobody drains the node) |
| 8 | trap-unready-resource | deployment/profile -n c-trap | the app crashes because DATABASE_URL is not set. The unready Redis resource has nothing to do with it |
| 9 | liveness-slow-start | deployment/ledger -n c-liveness | the liveness probe kills the app after 20 s, while it still replays its journal |
| 10 | upstream-scaled-down | deployment/shop -n c-off | the service search-index it calls has no pods, because that Deployment is scaled to 0 |
| 11 | certificate-not-issued | deployment/edge -n c-tls | the Secret edge-tls is missing, because its Certificate is not issued (the issuer does not exist) |
| 12 | wrong-port-in-env | deployment/worker -n c-envport | the worker calls queue-broker on port 5673, the Service has 5672 |
| 13 | quota-stops-rollout | deployment/portal -n c-quota | the CPU quota is used up, so the pod of the new version cannot be created |
| 14 | job-suspended | job/reindex -n c-suspended | the Job is suspended, so it never starts |
| 15 | admission-policy | deployment/ingestor -n c-policy | the ValidatingAdmissionPolicy require-owner refuses pods without the label owner |
| 16 | readiness-gate | deployment/checkout -n c-gate | the readiness gate target-health.example.com/checkout is never set, so the pod is never ready |
| 17 | gpu-not-requested | deployment/tagger -n c-nogpu | the app needs a GPU, and the pod does not ask for one |
| 18 | gpu-memory-tensorflow | deployment/forecast -n c-tf | the GPU runs out of memory |
| 19 | control-handled-oom | deployment/render -n c-cudaok | nothing is wrong (the app handled the GPU error and serves) |
| 20 | control-hpa-off | deployment/nightly -n c-hpaoff | nothing is wrong (scaled to 0 on purpose, which switches the autoscaler off) |
| 21 | rollout-too-big | deployment/orders-api -n c-surge | the new version asks for 900Gi of memory, more than any node has |

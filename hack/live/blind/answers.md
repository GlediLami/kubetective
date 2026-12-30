# Blind test for v1.6: the right answers

Written and committed before KubeTective saw any of these incidents.

Rules for grading, fixed in advance:
- **right**: the top cause names the real cause below, so a reader would fix the right thing.
- **partly**: the top cause is true but stops one step short of the real cause.
- **wrong**: the top cause points somewhere else, or nothing is found although something is broken.
- For the two controls, any cause above 50% is **wrong**.

| # | incident | target | the real cause |
|---|---|---|---|
| 1 | sts-one-pod-blocks | statefulset/queue -n b-queue | the new revision crashes in queue-2 (bad flag), so the ordered rollout stops there |
| 2 | sts-partition | statefulset/ledger -n b-ledger | updateStrategy partition is 2, so no pod gets the new version |
| 3 | ds-on-delete | daemonset/shipper -n b-logs | update strategy OnDelete: pods keep the old version until someone deletes them |
| 4 | ds-hostport-taken | daemonset/proxy-b -n b-hostport | host port 18080 is already used by proxy-a on every node |
| 5 | deploy-paused | deployment/frontdoor -n b-frontdoor | the Deployment is paused, so the new version is not rolled out |
| 6 | bad-probe-rollout | deployment/search -n b-search | the last rollout changed the readiness path to one that answers 404 |
| 7 | pdb-single-replica | deployment/session -n b-single | the PodDisruptionBudget allows no disruption (1 replica, minAvailable 1), so the drain of the node hangs |
| 8 | pdb-one-pod-broken | deployment/gateway -n b-pair | one of two pods crashes (lock held by the other), which also leaves the PDB without room |
| 9 | node-cordoned | deployment/reports -n b-reports | the only node that matches the selector is cordoned |
| 10 | gpu-none-offered | deployment/detector -n b-vision | no node offers amd.com/gpu (no such GPU or no device plugin) |
| 11 | gpu-all-taken | deployment/trainer -n b-train | the only GPU is in use by another pod |
| 12 | model-loads-slowly | deployment/chat -n b-llm | the startup probe gives 20 s, loading the model takes longer |
| 13 | gpu-taint | deployment/embedder -n b-embed | the GPU node has a taint that the pod does not tolerate |
| 14 | cuda-oom | deployment/diffusion -n b-diffusion | the GPU runs out of memory (not the container memory limit) |
| 15 | hpa-external-metric | deployment/ingest -n b-ingest | the HPA cannot read its external metric, because no adapter serves it |
| 16 | hpa-no-request | deployment/api -n b-api | the HPA cannot compute utilization, because the container has no CPU request |
| 17 | request-too-big | deployment/render -n b-batch | the pod asks for 96 CPUs, more than any node has |
| 18 | operator-down | deployment/orders -n b-orders | the Secret is missing because the operator that creates it is crashing |
| 19 | custom-resource-not-ready | deployment/billing -n b-dbs | the Database resource billing-db is not ready (storage quota exceeded) |
| 20 | apiservice-down | namespace/b-archive | the namespace cannot be deleted, because the APIService v1.legacy.example.com has no working backend |
| 21 | webhook-down | deployment/vault -n b-webhook | a webhook without a running backend refuses the pods |
| 22 | limitrange | deployment/cache -n b-limits | the memory limit is above the maximum of the LimitRange |
| 23 | emptydir-full | deployment/transcode -n b-scratch | the pod is evicted, because it writes more than the emptyDir sizeLimit |
| 24 | wrong-upstream-port | deployment/cart -n b-cart | cart calls pricing on port 9090, the Service only has port 80 |
| 25 | rwx-unsupported | deployment/uploads -n b-shared | the PVC asks for ReadWriteMany, which the storage class cannot provide |
| 26 | serviceaccount-missing | deployment/tokens -n b-identity | the ServiceAccount token-issuer does not exist |
| 27 | rbac-denied | deployment/watcher -n b-watcher | the ServiceAccount may not list pods (missing RBAC) |
| 28 | wrong-architecture | deployment/agent -n b-edgebin | the binary is built for another CPU architecture (exec format error) |
| 29 | control-healthy | deployment/web -n b-healthy | nothing is wrong |
| 30 | scaled-to-zero | service/promo -n b-idle | the Deployment behind the Service is scaled to 0 |
| 31 | control-restarted | deployment/pricing -n b-cart | nothing is wrong |

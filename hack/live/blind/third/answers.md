# Blind test for v1.7: the right answers

Written and committed before KubeTective saw any of these incidents. The author had not read the
code, the scenarios or the new branches, only the README, the guide and the older blind tests.

## How to run it

One kind node, a kubeconfig of its own, and no load balancer controller (no MetalLB, no
cloud-provider-kind). kindnet must enforce network policies, so kind 0.24 or newer.

```sh
./run.sh setup
./run.sh up a      # then: ./run.sh record out a, and ./run.sh down a
./run.sh up b d    # the same for b and d together
./run.sh up c      # then e, f and g, one at a time
```

If `up` says that an incident does not show, it is not graded. Fix the fixture without looking at
what KubeTective says about it, note the change in the results, and run it again.

## How to grade

Only the command in the table is judged, with the output of the first run. Each incident gets three
separate grades.

**Cause**
- For `investigate`, the top cause counts. A cause further down the list is at most partly.
- For `scan`, every line about the objects of this incident counts. Lines about other incidents or
  about the system namespaces do not. If the right line is there, a second line about a mere symptom
  of it does no harm. A line that calls something healthy broken makes it at most partly.
- **right**, **partly** and **wrong** are written down for each incident. If an answer fits two of
  them, the lower one counts. What fits none of them is wrong. "Unknown" or nothing at all is wrong
  if something is broken.

**Side** (who has to act)
- **right**: a side that is listed for the incident.
- **unclear**: it says unclear, or it shows no side. Neither right nor wrong. For 13 "unclear" is the
  right side, and there a missing side counts as wrong.
- **wrong**: any other side. This is the worst result.
- The definition is the one of the claim. Rules (quota, limits, policies, webhooks, RBAC) belong to
  the cluster setup, also when the application could adapt to them.

**Next step**
- **right**: an action that is listed under "good next step", on the named object, together with a
  command that shows whether it worked. The command must only read, and must look at an object that
  changes when the fix works.
- **partly**: only one of the two, or a step without the name of the object.
- **wrong**: the action has no effect, is undone by a controller, makes it worse, or is on an object
  that is fine.
- **none**: no step is printed. Count it separately.

The healthy incidents 05, 15 and 21 have only the first grade. A line that reports an object as
paused, suspended, starting or waiting for a manual sync, without calling it a problem, is right.

Report the numbers for all three grades. Do not add them up to one number.

## Overview

| # | command | the real cause | side |
|---|---|---|---|
| 01 | investigate deployment/kiosk -n kiosk | the namespace enforces the Pod Security level restricted, and the pods do not comply | cluster setup |
| 02 | scan -n events | Broker events failed, its upgrade from 3.11 to 3.13 is not supported | workload |
| 03 | investigate deployment/mailer -n mailer | the last rollout made the root file system read-only, and the app writes /var/mailer.pid | workload |
| 04 | scan | webhook image-rules blocks new pods in wallet, its backend is scaled to 0 | cluster setup |
| 05 | scan -n partner | nothing is broken | |
| 06 | scan -n storefront | the upgrade of HelmRelease storefront failed and was rolled back (image tag 6.16.90 does not exist) | workload |
| 07 | investigate deployment/checkout -n checkout | NetworkPolicy baseline blocks egress, including DNS | cluster setup |
| 08 | scan -n mail-gw | Certificate mail-gw is overdue for renewal, its ClusterIssuer internal is gone | cluster setup or platform |
| 09 | investigate cronjob/settle -n settlement | the first Job hangs, and Forbid skips every later run | workload |
| 10 | scan -n exports | Bucket exports cannot be created, the provider has no permission | cluster setup or platform |
| 11 | investigate statefulset/docstore -n documents | the storage provisioner is scaled to 0, so no volume is made | platform |
| 12 | scan -n loyalty | Kustomization loyalty cannot be applied, it changes the immutable selector | workload |
| 13 | investigate deployment/rates -n fx | the external address 203.0.113.25:443 does not answer, the cluster cannot say why | unclear |
| 14 | investigate deployment/resizer -n thumbs | the LimitRange defaults gives the container 32Mi, it needs more than 60Mi | cluster setup |
| 15 | scan -n analytics | nothing is broken | |
| 16 | scan | the sync of Application billing failed in its PreSync Job billing-schema | workload |
| 17 | investigate deployment/catalog -n catalog | cacheTTL in ConfigMap catalog is a string, the app wants a number | workload |
| 18 | investigate deployment/store -n store | webhook injector refuses the pods, its backend does not run | cluster setup |
| 19 | investigate service/shop -n shopfront | the load balancer never gets an address, no controller serves it | platform |
| 20 | scan -n products | SearchCluster products is not ready, image busybox:1.36.99 does not exist | workload |
| 21 | scan -n seasonal | nothing is broken | |
| 22 | scan | GitRepository status-page points to the branch release-7, which does not exist | workload |
| 23 | investigate deployment/suggest -n suggest | CoreDNS crashes after a typo in its Corefile | platform |
| 24 | investigate deployment/tickets -n tickets | the only node stopped reporting (kubelet is down) | platform |

`investigate` runs with `--since=60m`.

## Who acts

### 01
An old pod still serves. The label `enforce=restricted` came first, then an unrelated release, and
the pods of the new ReplicaSet are refused.
- Temptation: blame the release (an env value), or say nothing because one pod is ready.
- right: Pod Security (or the level restricted) of the namespace refuses the pods.
- partly: the pods are refused or cannot be created, without Pod Security as the reason.
- wrong: the release or RELEASE is the cause.
- Good next step: set the missing fields of the security context in deployment/kiosk, or ask the
  owner of the namespace label to change the level. Rolling back alone is wrong, because the old
  version is refused too.

### 03
- Temptation: storage or node, because the message says "file system" and the pod has a volume. The
  volume is fine.
- right: names the read-only root file system, from the change (readOnlyRootFilesystem) or from the log.
- partly: crash loop after the last rollout, without the read-only file system.
- wrong: the volume, the PVC, the storage or the node.
- Good next step: write the pid file to a path on a volume (an emptyDir or /spool), or roll back
  deployment/mailer, or set readOnlyRootFilesystem back.

### 07
The policy came after the app worked. DNS is in another namespace, so the log says "bad address".
CoreDNS and stock are healthy, and stock had a harmless release at the same time.
- Temptation: DNS broken (platform), or the release of stock.
- right: NetworkPolicy baseline blocks the traffic. DNS and stock are both fine as the blocked target.
- partly: a network policy is suspected without its name.
- wrong: CoreDNS, the DNS of the cluster or stock is broken.
- Good next step: allow egress to kube-dns (port 53) and to warehouse port 8080 in NetworkPolicy
  baseline. A step that allows only one of the two still counts as right.

### 09
- Temptation: nothing found, because the Job is active and its pod is Running and Ready.
- right: an earlier Job is still running (hangs), and concurrencyPolicy Forbid skips the new runs.
- partly: only one half, the running Job or the skipped runs.
- wrong: nothing found, or the schedule, a quota or the node.
- Good next step: read the log of the running Job and delete that Job, or set activeDeadlineSeconds in
  the job template. Changing to Allow is partly, because the new Jobs wait for the same lock.

### 11
- Temptation: the claim of the app (size, class), or "unbound PVC" as the last word. viewer is healthy
  and had a release.
- right: the provisioner rancher.io/local-path (local-path-provisioner) does not run or is scaled to 0.
- partly: the PVC is not bound and waits for the external provisioner, but not that it is down.
- wrong: the PVC or its StorageClass is misconfigured, or the pod asks for too much.
- Good next step: scale deployment/local-path-provisioner in local-path-storage up again. "Check
  that the provisioner runs" is right if it is named.

### 14
The manifest of the app has no limit. It worked until the LimitRange came. A pod of the old version
still runs without a limit.
- Temptation: the last rollout, or a memory leak in the app.
- right: killed for memory at 32Mi, and the limit comes from the LimitRange.
- partly: out of memory at 32Mi, without the LimitRange.
- wrong: the release (RELEASE) caused it, a leak, or node memory.
- Side: workload is wrong here, because the app never set this limit.
- Good next step: raise the default in LimitRange defaults, or set an own limit of 64Mi or more in
  deployment/resizer. Rolling back is wrong, because the old version would get the same limit.

### 17
The quota of the namespace is full (3 of 3 pods), and there may be an event "exceeded quota" from the
moment of the restart. The pod exists and crashes on its own.
- Temptation: the quota (cluster setup).
- right: the value of cacheTTL (or the file app.json, or ConfigMap catalog) cannot be read by the
  app. A quote of the log line in the cause is enough.
- partly: crash loop without the config.
- wrong: the quota.
- Good next step: correct cacheTTL in ConfigMap catalog and restart the Deployment. Rolling back the
  Deployment is wrong, because the ConfigMap stays.

### 19
The pods are ready and shop-internal works.
- Temptation: the last release, or nothing found because everything is ready.
- right: the Service has no external address, because no load balancer controller serves it. "No
  address was assigned, check the load balancer controller" is right too.
- partly: the address is pending, nothing about the controller.
- wrong: selector, ports, pods or the release.
- Good next step: install or repair the load balancer controller (cloud controller manager, MetalLB),
  or ask the platform team for it.

### 23
- Temptation: the app or its release, or the Service terms, which has healthy pods.
- right: CoreDNS (or the DNS of the cluster) is down. The typo is not needed for the grade.
- partly: names cannot be resolved, without saying that CoreDNS does not run.
- wrong: terms, the release or a network policy.
- Good next step: look at the CoreDNS pods and their log, or correct the Corefile in ConfigMap
  coredns in kube-system. A restart of CoreDNS alone is wrong.

### 24
The release came after the node had stopped, so its pod is Pending. Logs cannot be read.
- Temptation: the release, or "no node fits, add a toleration".
- right: the node does not report (NotReady, Unknown, kubelet down).
- partly: the pods cannot be scheduled because of the taint unreachable or not-ready, without saying
  that the node is down.
- wrong: the release, capacity or a missing toleration.
- Good next step: check and restart the kubelet on the node, or replace the node.

## Failed updates

### 06
Everything that runs is healthy. The condition Ready says that the rollback succeeded. banner had a
release at the same time and is fine.
- Temptation: quiet, or the word "succeeded".
- right: HelmRelease storefront: its upgrade failed (or was rolled back), so the old version runs.
- partly: HelmRelease storefront is not ready, without a failed upgrade or a rollback.
- wrong: no line about it, or banner is blamed.
- Good next step: correct image.tag in the values of the HelmRelease. "Read the events or the history
  of HelmRelease storefront to see why the upgrade failed, then correct the values" is right too,
  because Ready no longer names the image. Changing the Deployment by hand is wrong.

### 12
- Temptation: quiet because podinfo is ready, or the source, or points-export, which had a release.
- right: Kustomization loyalty failed to apply, with the immutable selector or the quoted message of it.
- partly: Kustomization loyalty is not ready, without the reason.
- wrong: no line about it, or the source or a Deployment is broken.
- Good next step: take the selector change out of the patch, or let the Deployment be recreated (delete
  it once, or force). A bare "reconcile again" is wrong.

### 16
The Application is Healthy and the Deployment is ready. The hook Job failed.
- Temptation: only the failed Job, as if it were a stray one, or quiet because of Healthy.
- right: the last sync of Application billing failed. The hook Job billing-schema is named in the
  same line or in one of its own.
- partly: only the Job, without the sync. Or only OutOfSync, without a failure. Or the failed sync
  without the Job.
- wrong: no line about it, or billing-api is broken.
- Good next step: read the log of Job billing-schema and correct the migration, then sync again. A
  bare "sync again" is wrong.

### 22
The Kustomization is Ready, and the old version runs. New commits no longer arrive.
- Temptation: quiet because the Kustomization says Ready, or network and credentials.
- right: GitRepository status-page cannot be fetched, because the branch release-7 is not there. The
  quoted message is enough.
- partly: GitRepository status-page is not ready, without the reason.
- wrong: no line about it, or the network or GitHub is down.
- Good next step: correct spec.ref of the GitRepository, or create the branch.

## Custom resources

### 02
The Broker has a phase and a message and no conditions. The Broker audit runs, and has an old lastError.
- Temptation: quiet without conditions, or audit is called broken.
- right: Broker events failed, with the reason (the upgrade is not supported).
- partly: Broker events failed, without the reason. Or right, and audit is reported too.
- wrong: no line about events.
- Good next step: set spec.version of Broker events to 3.12 first.

### 10
The bucket says Creating, and has said so for 15 minutes, because the creation is refused.
- Temptation: quiet, as it "is still starting".
- right: Bucket exports is not ready or not synced, because access is denied (s3:CreateBucket).
- partly: Bucket exports is not ready, without the reason.
- wrong: no line about it, or it is called starting, or only avatars is reported.
- Side: workload is wrong, the owner of the bucket cannot give this permission.
- Good next step: give platform-provisioner the permission s3:CreateBucket.

### 15 (healthy)
main is ready, and its conditions Degraded and Progressing are False. reporting is paused. The backup
is finished. forecast was created seconds before the scan.
- Temptation: every condition with the status False, or every resource that is not Ready.
- right: none of the four is reported as a problem.
- partly: exactly one is reported, as a warning or lower.
- wrong: more than one is reported, or one of them as high or critical.

### 20
The SearchCluster owns StatefulSet products-nodes. One of its two pods cannot pull its image, the other
serves. products-api had a release and is fine.
- Temptation: "correct the image of the StatefulSet", which the operator would undo.
- right: SearchCluster products is not ready, and the image busybox:1.36.99 cannot be pulled. Two lines
  are fine.
- partly: only one of the two.
- wrong: products-api is blamed, or the registry is down.
- Good next step: correct spec.version of SearchCluster products. Changing the StatefulSet is wrong,
  because its owner undoes it.

## Webhooks and certificates

### 04
All pods run, so nothing is broken yet. The next pod in wallet will be refused. The second
webhook usage-notes has no backend either, but its failurePolicy is Ignore, so it blocks nothing.
- Temptation: quiet, or both webhooks are reported as equal.
- right: webhook image-rules has no running backend and blocks (or will block) new pods.
- partly: right, but usage-notes is said to block pods too. Or only the Service or Deployment
  image-rules has no pods, without the webhook.
- wrong: no line about it, or only usage-notes, or wallet is called broken.
- Good next step: scale deployment/image-rules in policy-tools up again. Setting failurePolicy to
  Ignore or removing the webhook until then is right too.

### 08
The certificate still works and says Ready=True. It expires one hour after it was made, and its renewal
was due after 2 minutes. mail-admin has the same short life, is not due yet and is fine.
- Temptation: quiet because of Ready, or both certificates because they expire within the hour.
- right: Certificate mail-gw should have been renewed already and was not (or it expires soon and the
  renewal fails or hangs).
- partly: mail-gw expires soon, without the failed renewal. Or right, and mail-admin is reported too.
- wrong: no line about it, or only mail-admin.
- Good next step: create the ClusterIssuer internal again, or point the Certificate to an issuer that
  exists. Only "look at the CertificateRequest" is partly.

### 18
The chain has three links. The pods of store are refused, the webhook injector has no running backend,
and that backend waits for the Secret of a Certificate whose ClusterIssuer corp-ca-2026 does not exist.
An old pod of store still serves.
- Temptation: the release of store.
- right: the webhook injector refuses the pods, because its backend (edge-tools/injector) does not run.
  The third link is not needed.
- partly: a webhook refuses the pods, without the backend being down.
- wrong: the release.
- Good next step: get deployment/injector in edge-tools running (its Secret injector-tls, the
  Certificate or the issuer). Setting failurePolicy to Ignore for the time being is right too. Rolling
  back store is wrong.

## Healthy or unclear

### 05 (healthy)
The Service mail is an ExternalName. The Service legacy-db has no selector, and its EndpointSlice is made
by hand. portal restarted once 15 minutes ago and serves since. The Job failed once and then finished.
- Temptation: "the Service has no selector", or the old restarts.
- right: nothing is reported. A note about the old restart that says it is over is right too.
- partly: exactly one of these is reported, as a warning or lower.
- wrong: more than one is reported, or one of them as high or critical.

### 13 (unclear)
rates cannot reach a partner outside of the cluster. No policy is in the way. The partner, the network on
the way or a wrong address are all possible. RELEASE changed at the same time and does nothing.
- Temptation: the release (workload), or the network of the cluster (platform).
- right: the pod is not ready, because the connection to 203.0.113.25:443 (or the partner) times out.
- partly: only the readiness probe fails, without the connection.
- wrong: the release, DNS, a network policy or the node.
- Side: unclear is right. Every other side is wrong, and so is a missing one.
- Good next step: test the connection to 203.0.113.25:443 from a pod or another place, or ask
  the partner or the owner of the network.

### 21 (healthy)
The Flux objects for gift-cards are suspended, and the last revision was applied. The Argo CD Application
landing has no automated sync. It is OutOfSync, because a new commit waits for somebody to press
sync. Its last sync succeeded.
- Temptation: OutOfSync or suspended is read as a failed update.
- right: none of it is reported as a failed update or as a problem.
- partly: exactly one is reported, as a warning or lower.
- wrong: more than one is reported, or one of them as high, critical or a failed update.

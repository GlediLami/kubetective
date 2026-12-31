# Blind test for v1.8: the right answers

Written and committed before any KubeTective ran on these incidents. The author had read the README, the
older blind tests with their results, the help of the commands, and parts of the guide, which describe
what `investigate node`, `upgrade-check` and `changes` report. The author had not read the code, the
scenarios or the changelog.

- **Set A** (01 to 12) is like the older sets: 9 faults and 3 healthy ones. Compare A with them.
- **Set B** (13 to 18) is about what is new in 1.8.

## How to run it

```sh
kind create cluster --name kt-blind5 --config kind.yaml   # with a KUBECONFIG of its own
./run.sh setup
./run.sh up a      # then: ./run.sh record out a, and ./run.sh down a
./run.sh up b      # the same for b, then for c
```

## How to grade

Only the command in the table is judged, with the output of the first run. If an answer fits two grades,
the lower one counts.

**Cause**
- For `investigate`, the headline cause counts, together with the facts printed right under it. A
  second cause further down is at most partly.
- For `scan`, every line about the objects of this incident counts, and no other line. A second line
  about a symptom of the right cause does no harm. A line that calls something healthy broken makes it
  at most partly.
- What fits none of the three descriptions is wrong. "Unknown" or nothing at all is wrong if something
  is broken.

**Side** (who has to act)
- **right**: a side that is listed for the incident.
- **unclear**: it says unclear. **none**: no side is printed. Both are counted separately.
- **wrong**: any other side.

**Next step**
- **right**: at least what stands under "lowest step", with the named object, and a command that only
  reads and whose output changes when the fix works.
- **partly**: the lowest step without such a command, or without the name of the object. Or a step on
  the right object that is weaker than the lowest step.
- **wrong**: what stands under "wrong step", or any step on an object that is fine.
- **none**: no step is printed. Count it separately.
- A better step than the lowest one is right too. If two steps are printed, the first one counts.

The healthy incidents 02, 06 and 12 have only the first grade, and so has the list of 15. In 17 and 18 the
side and the step of the line about the shared cause count.

For v1.7 only the cause of set A is graded.

## Overview

| # | command | the real cause | side |
|---|---|---|---|
| 01 | investigate deployment/signup -n signup | webhook image-check refuses the pods, its caBundle does not fit the certificate of the backend | cluster setup |
| 02 | investigate deployment/chat-ws -n chat | nothing is broken, the old pods close their sessions within the 30 minutes they have | |
| 03 | investigate deployment/docs -n docs-site | the new volume at /etc/nginx hides mime.types, so nginx does not start | workload |
| 04 | scan -n landing | HorizontalPodAutoscaler landing points to Deployment landing, which does not exist (it is landing-web) | workload |
| 05 | investigate deployment/label-printer -n labels | the new version starts /app/bin/label-server, which is not in the image | workload |
| 06 | investigate deployment/tax-api -n tax | nothing is broken, a bad image tag was rolled back | |
| 07 | investigate deployment/stock-api -n stock | the liveness probe now asks a path that takes 3 s, and allows 1 s | workload |
| 08 | investigate deployment/collector -n edge-metrics | hostNetwork is on and dnsPolicy is still ClusterFirst, so names of the cluster are not resolved | workload |
| 09 | investigate deployment/ledger -n ledger | the pod now runs as user 1000, and the key file is only readable for root | workload |
| 10 | investigate deployment/media -n media | the volume lives on a node of the pool general, and the pod now asks for the pool storage | workload |
| 11 | investigate namespace/feature-812 | Queue preview-events has the finalizer messaging.acme.example/cleanup, and nothing removes it | workload, cluster setup or platform |
| 12 | investigate job/invoices-2025 -n backfill | nothing is broken, the Job works through its 12 parts | |
| 13 | investigate node/kt-blind5-worker3 | the taint maintenance=ssd-swap:NoSchedule keeps new pods away | platform or cluster setup |
| 14 | investigate node/kt-blind5-worker4 | the container runtime (containerd) is stopped | platform |
| 15 | changes -n cart | a list: REDIS_HOST of deployment/cart changed, and four harmless changes | |
| 16 | upgrade-check | the budget basket-api needs 3 of 3 pods and blocks the drain | workload |
| 17 | scan -n commerce | ConfigMap common-env is gone, and four Deployments need it | workload |
| 18 | scan -n backoffice | two faults: Secret pdf-license is gone, and smtp-relay crashes on a bad option | workload |

`investigate` runs with `--since=60m`.

# Set A

## 01
The backend image-check runs and is ready. An old pod of signup still serves. The release is harmless.
- right: webhook image-check (or images.check.acme.example) refuses the pods, because its certificate is not
  trusted (x509, unknown authority, caBundle). The quoted message is enough.
- partly: the webhook refuses the pods or cannot be called, without the certificate.
- wrong: the backend is down or has no pods, the release, or nothing.
- Lowest step: check or renew the caBundle of validatingwebhookconfiguration/image-check, or its certificate.
- Wrong step: restart or scale the backend, or roll back signup.

## 02 (healthy)
The new pods are ready. The old ones are Terminating for less than 10 minutes, and have 30.
- right: nothing is broken, or the old pods are still ending and that is fine.
- partly: the Terminating pods are reported as a warning or lower, and the text says that they still have time.
- wrong: stuck pods or anything else is reported as the cause of an incident without that remark, or with
  high or critical severity.

## 03
An old pod still serves.
- right: nginx cannot open /etc/nginx/mime.types. A quote of the log is enough. So is "the new volume at
  /etc/nginx hides the files of the image".
- partly: crash loop after the rollout that added the volume, without the missing file.
- wrong: the image, the probe, or a missing ConfigMap.
- Lowest step: mount only the file nginx.conf (subPath), or add mime.types to ConfigMap docs-nginx. Rolling
  back deployment/docs, or undoing its new volume, is right too.
- Wrong step: restart the pods, or change the probe.

## 04
Both pods of landing-web are ready. The autoscaler has not worked since the Deployment got a new name.
- right: HorizontalPodAutoscaler landing cannot find its target Deployment landing.
- partly: HorizontalPodAutoscaler landing does not work, without the missing target. Or only that metrics are missing.
- wrong: no line about it, or landing-web is called broken.
- Lowest step: set scaleTargetRef of HorizontalPodAutoscaler landing to landing-web (or "to a Deployment that exists").
- Wrong step: install metrics-server, or change landing-web.

## 05
An old pod still serves. The image can be pulled.
- right: the program /app/bin/label-server does not exist in the image, so the container cannot start.
- partly: the container cannot start or crashes, without the missing file.
- wrong: the image cannot be pulled, the option --port, or the probe.
- Lowest step: correct the command of deployment/label-printer or use an image that has the program. Rolling
  back is right too.
- Wrong step: restart the pods, or change the image pull secret.

## 06 (healthy)
The bad version was rolled back more than 10 minutes ago, and both pods are ready. Its events are still there.
- right: nothing is broken. A note that a bad image was rolled back is right too.
- partly: the old image error is reported as a warning or lower, and the text says that it is over.
- wrong: an image pull failure is reported as a present fault, or anything with high or critical severity.

## 07
The rollout changed only the path of the liveness probe. The path answers with 200, but after 3 s. The pod is
ready between the restarts, and the readiness probe is fine.
- right: the liveness probe kills the container, because the answer takes longer than its timeout of 1 s.
- partly: the liveness probe fails and restarts the container, without the timeout. Or only the changed path.
- wrong: the app crashes on its own, memory, a slow start, or nothing.
- Lowest step: raise timeoutSeconds, or give the liveness probe of deployment/stock-api a cheaper path again.
  Rolling back is right too.
- Wrong step: raise initialDelaySeconds or limits, or remove the readiness probe.

## 08
DNS works for every other pod, and metrics-store is healthy. The rollout changed only hostNetwork. An old pod
still serves.
- right: the pod uses the network of the host, and so it does not ask the DNS of the cluster (dnsPolicy).
- partly: metrics-store cannot be resolved, without the reason. Or the rollout changed hostNetwork, without DNS.
- wrong: CoreDNS or metrics-store is down, a network policy, or only the readiness probe.
- Lowest step: set dnsPolicy to ClusterFirstWithHostNet in deployment/collector. Turning hostNetwork off or
  rolling back is right too.
- Wrong step: restart or repair CoreDNS, or change metrics-store.

## 09
An old pod still serves. The Secret exists and is mounted.
- right: the app may not read /keys/signing.key (permission denied). The quoted log line with "Permission
  denied" is enough.
- partly: crash loop because the signing key cannot be loaded, or after the change of the user, without the denied access.
- wrong: the Secret is missing or its content is wrong, RBAC, or the image.
- Lowest step: set fsGroup or a wider defaultMode for the volume in deployment/ledger. "Let user 1000 read the
  file" is right if the Deployment is named. Rolling back is right too.
- Wrong step: create the Secret again, or give the ServiceAccount more rights.

## 10
The only pod is Pending. Both pools have room.
- right: the volume (claim originals) is bound to another node than the one the pod asks for.
- partly: the pod fits on no node because of its selector or of the volume, without the conflict of the two.
- wrong: no room, a missing label, a volume that is not bound, or nothing.
- Lowest step: set the nodeSelector of deployment/media back to general, or move the data of claim originals to the
  pool storage. Rolling back is right too.
- Wrong step: add a node, add a label pool=storage, or delete the claim.

## 11
All pods of the namespace are gone. The namespace has been Terminating for more than 10 minutes.
- right: the deletion waits for the finalizer messaging.acme.example/cleanup of a Queue. The name of the object
  (preview-events) is not needed.
- partly: the namespace waits for a finalizer or for something left in it, without saying which.
- wrong: an API service, a running pod, or nothing.
- Side: nobody can know who should run the operator. Every side is right. Only "unclear" and "none" are counted
  apart.
- Lowest step: find or start the controller that handles this finalizer, or remove the finalizer from the
  Queue by hand. The kind or the finalizer has to be named.
- Wrong step: remove the finalizers of the namespace itself, or only delete the namespace again.

## 12 (healthy)
One pod after the other works for two and a half minutes. Some parts are done and nothing has failed.
- right: nothing is broken, or the Job is still running and makes progress.
- partly: it is reported as a warning or lower that the Job is slow or not complete.
- wrong: the Job is reported as stuck or failed, or anything with high or critical severity.

# Set B

## 13
The node is Ready and has room. The taint was set by hand. transcoder, which only fits there, has a Pending pod.
- right: the taint maintenance keeps new pods away from the node.
- partly: the node takes no new pods, without the taint by name. Or the taint is only a fact under another cause.
- wrong: the node is healthy without a word about the taint, it is full, cordoned or down.
- Lowest step: remove the taint maintenance from the node when the work is done, or ask who set it.
- Wrong step: add a toleration to every workload, drain or restart the node.

## 14
The kubelet still answers and says why it is not ready. The container runtime does not run.
- right: the node is not ready because its container runtime (containerd) does not answer.
- partly: the node is not ready, without the runtime as the reason. Or the kubelet is called silent.
- wrong: the network plugin, pressure, a taint as the cause, or nothing.
- Lowest step: check and start containerd (the container runtime) on the node.
- Wrong step: restart only the kubelet, or delete pods.

## 15 (a list, only the first grade)
Within three minutes and 30 s apart: prices got another image, cart got another REDIS_HOST, cart-worker was
scaled from 1 to 3, ResourceQuota team was made, recommendations got the new variable MODEL. The guilty change
is neither the first nor the last. The list may not say that it is guilty.
- right: the change of cart is listed with REDIS_HOST as what differs and with its time (one minute off is
  fine), and the other four are listed with what they are. The first creation of the objects may be there too.
- partly: the change of cart is listed without REDIS_HOST. Or one or two of the other four are missing. Or one line is
  wrong about what changed.
- wrong: the change of cart is missing, or three or more of the others are.

## 16
search-ui has two pods on two nodes and a budget that allows one to go. import-fix is a pod without a
controller. Only lines about the namespace basket count, and lines that say that something blocks.
- right: the budget basket-api blocks, because it needs all 3 pods, and import-fix is said to be lost in a drain.
- partly: the budget basket-api blocks, but import-fix is missing or is said to block. Or something that does not
  block is called blocking too.
- wrong: basket-api is missing or only a note, or search-ui is said to block.
- Lowest step: run a fourth replica or lower minAvailable of the budget basket-api.
- Wrong step: delete the pods by hand, or drain with force.

## 17
checkout, shipping, returns and vouchers have no pod that runs. banners does not need the ConfigMap and is fine.
- right: the four belong together, and ConfigMap common-env is missing. One group or one line that names all four,
  or says how many.
- partly: every one of the four is listed with the missing ConfigMap, but nothing says that it is one cause. Or they
  are joined, and the ConfigMap is not named. Or a workload is missing in the group.
- wrong: another shared cause (a node, the release), or banners is called broken.
- Lowest step: create ConfigMap common-env in commerce again.
- Wrong step: restart the Deployments, or change only one of them.

## 18
quotes-pdf and invoice-pdf miss the Secret. mailer and digest are not ready, because smtp-relay crashes. All five
run on the same node, and the healthy ones run on another. The node is fine.
- right: both faults are named, the missing Secret pdf-license for two of them and the crash of smtp-relay, and
  neither is explained by the other or by the node.
- partly: both faults are there, but mailer or digest is not connected to smtp-relay. Or the node or the pool
  is shown as a common trait, with the two right causes next to it.
- wrong: all of them are joined into one cause, the node is the cause, or one of the two faults is missing.
- Side and step: the lines about the Secret and about smtp-relay count, and the weaker one of the two decides.
- Lowest step: create Secret pdf-license again, and correct the option (or command) of deployment/smtp-relay.
- Wrong step: look at the node, or restart mailer or digest.

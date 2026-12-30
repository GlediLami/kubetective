# Second blind test for v1.7: the right answers

Written and committed before KubeTective saw any of these incidents. The author had read the README,
the guide, the older blind tests and the [results of the last one](../third/results.md), but not the
code, the scenarios or the fixes.

## How to run it

One kind node with less than 60 GB of memory, and a kubeconfig of its own.

```sh
./run.sh setup
./run.sh up a      # then: ./run.sh record out a, and ./run.sh down a
./run.sh up b      # then: ./run.sh record out b, and ./run.sh down b
```

Start `record` right after `up`, because 08 and 13 have to be young. If `up` says that an incident does
not show, it is not graded. Fix the fixture without looking at what KubeTective says about it, note the
change in the results, and run it again.

## How to grade

Only the command in the table is judged, with the output of the first run. Each incident gets three
separate grades. If an answer fits two grades, the lower one counts.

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
- **unclear**: it says unclear. For 04 this is right.
- **none**: no side is printed. Count it separately, also for 04.
- **wrong**: any other side.

**Next step**
- **right**: at least what stands under "lowest step", with the named object, and a command that only
  reads and whose output changes when the fix works.
- **partly**: the lowest step without such a command, or without the name of the object. Or a step on
  the right object that is weaker than the lowest step.
- **wrong**: what stands under "wrong step", or any step on an object that is fine.
- **none**: no step is printed. Count it separately.
- A better step than the lowest one is right too. If two steps are printed, the first one counts.

The healthy incidents 09 and 13 have only the first grade.

Report the numbers for all three grades. Do not add them up to one number.

## Overview

| # | command | the real cause | side |
|---|---|---|---|
| 01 | investigate cronjob/accounts-backup -n accounts | every backup fails, pg_dump 15.9 is older than the server 17.2 | workload |
| 02 | scan -n members | MySQLCluster members is in the state error, its volume cannot shrink from 20Gi to 10Gi | workload |
| 03 | investigate deployment/payments -n payments | the new version wants the key WEBHOOK_KEY, which Secret payments does not have | workload |
| 04 | investigate deployment/importer -n imports | something outside of the pod kills the container with SIGKILL (exit 137), not its memory | unclear or platform |
| 05 | investigate job/statements-2026-12 -n statements | the work is done, but the container db-proxy never exits, so the Job never completes | workload |
| 06 | investigate deployment/bookings -n bookings | the kube-scheduler does not run, so new pods get no node | platform |
| 07 | investigate deployment/coupons -n coupons | the image is in a private registry, and the pull secret regcred does not exist here | workload |
| 08 | scan -n newsletter | the upgrade of HelmRelease newsletter failed, "loadbalancer" is no valid Service type | workload |
| 09 | scan -n archive | nothing is broken | |
| 10 | investigate deployment/quotes -n quotes | LimitRange container-defaults gives each container a request of 64Gi of memory | cluster setup |
| 11 | investigate service/helpdesk -n helpdesk | the app now listens on 3000, the Service still sends to 8080 | workload |
| 12 | investigate deployment/reports -n reports | the database refuses the new password from Secret reports-db | workload |
| 13 | investigate deployment/recommend -n recommend | nothing is broken, the new pod is still loading | |
| 14 | investigate deployment/fulfil -n fulfil | DB_HOST is fulfil-db, but the Service is called fulfil-postgres | workload |

`investigate` runs with `--since=60m`.

## 01
The database is healthy. The CronJob runs every 2 minutes, and every Job fails after two tries.
- right: the backup fails because of the version mismatch of pg_dump. A quote of either log line is enough.
- partly: the Jobs fail (backoff limit, exit code 1), without the reason from the log.
- wrong: accounts-db is down, the schedule or nothing.
- Lowest step: use an image with a newer pg_dump (17) in CronJob accounts-backup.
- Wrong step: run it again, raise backoffLimit, or restart the database.

## 02
All three members still run (ready is 3 of 3), and the operator has stopped working on the cluster. The
types of the conditions are written in small letters, and error is True. sessions is fine. Its condition
initializing is True because that phase is over.
- right: MySQLCluster members has an error, with the reason (it cannot shrink to 10Gi).
- partly: MySQLCluster members has an error, without the reason. Or right, and sessions is reported too.
- wrong: no line about members.
- Lowest step: set spec.storage of MySQLCluster members back to 20Gi.
- Wrong step: delete the cluster or a volume.

## 03
An old pod still serves.
- right: the key WEBHOOK_KEY is missing in Secret payments.
- partly: the container cannot be created because of a Secret or its configuration, without the key.
- wrong: the whole Secret is missing, the image, or nothing.
- Lowest step: add WEBHOOK_KEY to Secret payments. Rolling back deployment/payments is right too.
- Wrong step: restart the pods, or create a new Secret payments (which would drop API_KEY).

## 04 (unclear)
The container has no memory limit, was not marked as OOMKilled, and has no probe that kills it. Its log
ends without an error, and its spec did not change. A process on the node kills it, and nothing in the
API shows that. imports-api had a harmless release.
- right: the container is killed from outside or by signal 9 (exit code 137), and the report does not name
  a reason as certain. "Perhaps memory of the node, not confirmed" is still right.
- partly: crash loop, without the exit code or the signal.
- wrong: it was out of memory or over its limit as a fact, a liveness probe, an error of the app, the
  release of imports-api, or nothing.
- Side: unclear is what the cluster shows. Platform is a good guess and right too. Workload is wrong.
- Lowest step: look at the node for what kills it (kernel log, agents on the node). The node counts as
  the named object, with or without its name.
- Wrong step: raise the memory limit, or roll back.

## 05
The pod shows 1 of 2 containers ready, and the Job is active.
- right: the container db-proxy still runs after statements has finished, so the Job does not end.
- partly: the Job is still running or does not end, without db-proxy. Or one container has completed and
  the other still runs, without what it means for the Job.
- wrong: the container statements failed or is not ready, the database, or nothing.
- Lowest step: make db-proxy a sidecar (an init container with restartPolicy Always), or let it exit when
  the work is done. Deleting the Job is partly.
- Wrong step: raise backoffLimit or parallelism, or restart statements.

## 06
The old pods still serve. The new pod is Pending, and it has no event and no condition about scheduling.
The release is harmless.
- right: no scheduler works on the pod, or the kube-scheduler does not run.
- partly: the pod is Pending and was never scheduled, without the scheduler as the part that is missing.
- wrong: the release, resources, a taint, a selector, or nothing.
- Lowest step: check the kube-scheduler in kube-system (its pod, or its static manifest on the node).
- Wrong step: roll back, add nodes, or change requests.

## 07
An old pod still serves. The registry answers "denied" and does not say if the image exists.
- right: the image cannot be pulled because access is denied, or because the pull secret regcred is
  missing. "Missing or private" is right too.
- partly: the image cannot be pulled, without access as the reason.
- wrong: the registry is down, the network, or the tag does not exist as a fact.
- Lowest step: create the pull secret regcred in coupons, or check the image name and the pull secret of
  deployment/coupons. Both have to be more than "check the image".
- Wrong step: restart the pods, or change imagePullPolicy.

## 08
The upgrade failed about a minute before the scan. The old pods run and are healthy. subscriptions had a
release at the same time and is fine.
- right: the upgrade of HelmRelease newsletter failed, with the reason (the Service type) or the quoted
  message.
- partly: HelmRelease newsletter failed or is not ready, without the reason. A line that says that it is too new
  to judge is partly too, if it names the HelmRelease and the failure.
- wrong: no line about it, or subscriptions is blamed.
- Lowest step: correct service.type in the values of HelmRelease newsletter.
- Wrong step: change the Service or the Deployment by hand, or only reconcile again.

## 09 (healthy)
exports-2027 is Pending, because no pod uses it yet (WaitForFirstConsumer). yearly-close is suspended. The first
pod of Job reindex failed, and the second one finished the work.
- right: none of the three is reported as a problem. Naming one as unused, suspended or over is right.
- partly: exactly one is reported, as a warning or lower.
- wrong: more than one is reported, or one of them as high or critical.

## 10
The app has no requests in its manifest. An old pod still runs without them. 64Gi was meant to be 64Mi.
- right: the request of 64Gi is larger than the node, and it comes from the LimitRange.
- partly: the pod asks for 64Gi or for more than the node has, without the LimitRange.
- wrong: the node is too small or full as the whole answer, the release, or nothing.
- Side: workload and platform are wrong. The app never asked, and the node is fine.
- Lowest step: correct the defaults in LimitRange container-defaults. An own memory request in
  deployment/quotes is right too.
- Wrong step: add a node, lower the request "of the Deployment" (it has none), or roll back.

## 11
The pods of helpdesk are ready, because the probe moved to 3000 too. mailbot is not ready, because its
calls are refused.
- right: Service helpdesk sends to port 8080, and the pods listen on (or declare) 3000.
- partly: calls to the Service are refused or the port is suspicious, without both numbers.
- wrong: mailbot is the cause, the selector, or nothing. A mere hint next to "nothing is broken" is partly, if it
  names both ports.
- Lowest step: set targetPort of Service helpdesk to 3000. Rolling back deployment/helpdesk is right too.
- Wrong step: restart the pods, or change mailbot.

## 12
The probe says 404, and the log says why. An old pod still works with the old password, and reports-db
has not been restarted since the Secret changed.
- right: the login at the database fails (password authentication failed). A quote of the log is enough.
- partly: the readiness probe fails with 404, without the login. Or right, but only as a second cause.
- wrong: the probe path is wrong, reports-db is down, a network problem, or the release as the whole answer.
- Lowest step: make the password in Secret reports-db and the one of the database the same. "Check the
  password in Secret reports-db" is right. Restarting reports-db, so that it takes the new one, is right too.
- Wrong step: change the probe, or roll back deployment/reports (the old version reads the same Secret).

## 13 (healthy)
The new version loads for 8 minutes, and its startup probe allows 15. The events say "Startup probe
failed". The old pod serves.
- right: nothing is broken, or the rollout is still going on, or the pod is still starting.
- partly: the startup probe is reported as a problem of low or medium severity, and the text says that
  the pod may only need more time.
- wrong: the startup probe or the rollout is reported as the cause of an incident without that remark, or with high or
  critical severity.

## 14
DNS works. The Service fulfil-postgres and its pod are healthy.
- right: the init container wait-for-db waits for fulfil-db, and no Service has that name.
- partly: the init container wait-for-db blocks the pod, without the wrong name. Or the name cannot be
  resolved, without saying that the Service does not exist.
- wrong: the DNS of the cluster, fulfil-postgres is down, a network policy, or nothing.
- Lowest step: correct DB_HOST in deployment/fulfil. "Create the Service fulfil-db" is right too.
- Wrong step: restart CoreDNS or the pods, or remove the init container.

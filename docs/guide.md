# Using KubeTective

Everything the [README](../README.md) leaves out. [cli.md](cli.md) lists every command.

## Usage

```sh
kubetective investigate deployment/checkout -n prod --since=30m
kubetective investigate pod/checkout-7f84c9 -n prod
kubetective investigate service/checkout -n prod
kubetective investigate cronjob/backup -n prod
kubetective scan                       # rank everything that is broken
kubetective incidents                  # list recorded investigations
kubetective incidents --severity high  # only some of them
kubetective incidents prune --older-than 30d   # what would be removed, --yes removes it
kubetective replay <incident-id>       # run one again
kubetective incidents resolve <incident-id> "rolled back 9f2c1a7"
kubetective action <incident-id>       # preview a fix (read-only)
kubetective doctor                     # check kubeconfig, permissions, store and sources
```

Supported targets are `pod`, `deployment`, `statefulset`, `daemonset`, `job`,
`cronjob`, `service`, `ingress`, `httproute`, `gateway`, `certificate`,
`hpa` and `namespace`. For
[failed updates](#failed-updates) there are also `kustomization`, `helmrelease` and
`application`, and the Flux sources `gitrepository`, `ocirepository`, `helmrepository`,
`helmchart` and `bucket`.

### The report

The text report is short. It has the cause, [who acts](#who-acts), up to four facts, the next
step, a command that shows whether the fix worked, and what was not checked:

```
$ kubetective demo upstream
deployment/prod/front: UPSTREAMDOWN, high, 80%

CAUSE: Upstream dependency: service back has no ready endpoints, because it
  waits for service db, which is also down
WHO ACTS: unclear. The service db is down, and no broken pod was seen behind it.
FACTS:
  + service back has no ready endpoints (0 of 1)
  + pod back-abc12-x1 behind it is failing (NotReady)
  + this pod is configured to call it (env BACK_URL)
  + back in turn waits for service db, which is also down
NEXT: look at service/prod/db first, not at deployment/front
CHECK: kubectl get endpointslices -l kubernetes.io/service-name=db -n prod
NOT CHECKED: nodes
```

- `+` is a fact for the cause, `-` is one against it.
- **NEXT** names the thing to change when the facts name it. If they do not, it is general
  advice for this kind of cause.
- **CHECK** only reads. Run it after the fix. It is missing when there is nothing to ask for.
- **HINT** names a deploy of Argo CD or Flux shortly before the failure. Nothing shows that it
  changed the workload, so it is not the cause and moves no points. Look at it when the cause
  does not explain enough:

  ```
  HINT: Argo CD application shop deployed revision 9f2c1a7d 2 minutes before the
    failure. Nothing shows that it changed a.
  ```

  It also says when Flux could not apply its newest change. The workload can be healthy then.
- **NOTE** is something to know that is no fault, such as a workload with 0 replicas. It stands in
  place of the cause.

- **NOT CHECKED** lists what could not be read. The cause can be there. The line is missing when
  there is nothing to say. See [what was not visible](#who-acts).
- **RECORD** is the id of the saved incident. A replay of a file has no such line.

`--details` prints everything: all evidence with its points, the timeline, what changed, the
relationships and every gap. It works with `investigate`, `replay`, `alert` and `demo`. Up to
v1.6 this was the default.

`--format=markdown` prints a report for a pull request or a postmortem.
`--format=json` prints everything, with or without `--details`.

### Exit codes for scripts

`--exit-code` works with `investigate`, `replay` and `alert`.

| Code | Meaning |
|---|---|
| 0 | No incident, or one below the threshold |
| 1 | Wrong usage |
| 2 | The verdict has at least the given severity (default `high`, or for example `--exit-code=critical`) |
| 3 | No verdict: the cluster or the target could not be read, or the target does not exist |

A failure without a known cause counts as `high`.

### Seen before

When the same workload fails for the same reason again, the report says so and
shows what fixed it last time. The fix comes from `kubetective incidents resolve`.

An action applied with `kubetective action --apply` was only tried. It counts as the fix
when a later investigation finds the workload healthy, and the same cause does not return
within an hour. Until then the report says `tried before: ..., and it came back`.

### With access to one namespace

You do not need rights for the whole cluster. `scan` tries all namespaces first. If that is
refused, it scans the namespace of the current context and says so:

```
$ kubetective scan
only namespace team-a was scanned, because this account may not list pods in all namespaces. Problems elsewhere are not visible
nothing is broken (2 pods checked)
a scan never checks: Helm releases without Flux or Argo CD, volume usage, storage systems, TLS Secrets without cert-manager
```

`kubetective scan -n team-a` picks a namespace. `kubetective scan -A` wants all of them and
fails when that is not allowed. Use it for a scheduled scan, so that lost rights do not look
like a quiet cluster.

The last lines of a scan name what it did not check. A kind that could not be read is
on a line of its own, because your account may not read it or because the API server gave an
error, such as a timeout. `pods in prod` on that line means that a node is cordoned, and that nobody
knows whether a disruption budget in `prod` holds up its drain. The areas that no scan looks at are
always there.

`kubetective doctor` asks the API server what your account may read. This changes nothing.

```
  WARN  access
       team-a: 20 of 32 reads allowed
       nodes unreadable: node causes will be missing
       leases and volumeattachments and csinodes unreadable: volumes that hang at a node, and its last sign of life will be missing
       storageclasses unreadable: whether a full volume claim can grow, and whether a new one waits for the scheduler will be missing
       persistentvolumes unreadable: volumes that keep a pod on one node will be missing
       ingressclasses unreadable: ingress classes that do not exist will be missing
       networkpolicies unreadable: network policies that block traffic will be missing
       apiservices unreadable: why an API that blocks a deletion is down will be missing
       customresourcedefinitions unreadable: custom resources that a pod waits for will be missing
       validatingwebhookconfigurations and mutatingwebhookconfigurations unreadable: webhooks that can block every new pod will be missing
       no access to all namespaces: a scan covers team-a only
```

It fails only when pods cannot be read at all. `kubetective doctor -n <namespace>` checks
another namespace. [deploy/rbac.yaml](../deploy/rbac.yaml) grants every read on the list. For one namespace use
[deploy/rbac-namespace.yaml](../deploy/rbac-namespace.yaml), see [roles](#ready-made-roles).

`investigate` works with the same rights. Each kind that was refused is one line under
EVIDENCE GAPS:

```
EVIDENCE GAPS
  ! no permission to read networkpolicies. Not checked: network policies that block traffic [permission]
  ! no permission to read nodes. Not checked: node causes [permission]
```

Logs, ConfigMaps, network policies and old revisions can only explain a failure. When nothing
is broken, a refusal of those is not listed. The DNS check is listed only when an event or a
log is about DNS.

A name that does not exist is the whole answer:

```
$ kubetective investigate deployment/wbe
deployment/wbe does not exist in namespace team-a. Did you mean deployment/web?
```

### Ready-made roles

| File | What it gives |
|---|---|
| [deploy/rbac.yaml](../deploy/rbac.yaml) | Reads in the whole cluster. No write verb |
| [deploy/rbac-namespace.yaml](../deploy/rbac-namespace.yaml) | Reads in one namespace, with a Role instead of a ClusterRole |
| [deploy/rbac-custom-resources.yaml](../deploy/rbac-custom-resources.yaml) | An example for the [custom resources](#custom-resources) of your operators. Add it to one of the two above |
| [deploy/rbac-actions.yaml](../deploy/rbac-actions.yaml) | The two write verbs for `kubetective action --apply`, in one namespace |

Each file has the namespace `prod` or `kubetective` in it. The comments at the top say what to
replace. A Role cannot give the right to read nodes, webhook configurations and other things
without a namespace. The comments list them, and a report names what it could not read.

Since v1.8.0 the roles also list `resourcequotas`. Only `kubetective changes` reads them. With an
older role it names them as not checked, and the rest of the list is there.

**When you update from v1.6 or older.** `deploy/rbac.yaml` had the write role
`kubetective-actions` in the namespace `prod`. Now it is in its own file.

- `kubectl apply` does not delete the old role. It stays, and the actions keep working. If you
  do not want it, remove it: `kubectl -n prod delete rolebinding,role kubetective-actions`.
- Argo CD and Flux with pruning, and `kubectl apply --prune`, do delete it. If you use the
  actions, add `deploy/rbac-actions.yaml` first.

### What a scan finds

A scan lists three kinds of problems, worst first: broken workloads, updates that did not go
in, and custom resources that are not ready.

```
$ kubetective scan
6 problem(s): 1 broken workload(s), 4 failed update(s), 1 kind(s) of custom resources that are not ready, 1 pods checked

 1. HIGH     deployment/prod/web  (1/1 pods failing)
    Image pull failure: ImagePullBackOff (Back-off pulling image) (89%)
    also failing because of it: kustomization/flux-system/web
    who acts: unclear
    next: find out why image registry.example.com/web:2.4 cannot be pulled: kubectl describe pod web-5d-x1 -n prod. Change deployment/web in Git, because Flux Kustomization web can undo a change in the cluster
    details: kubetective investigate deployment/web -n prod
...
 4. HIGH     helmrelease/shop/redis
    Flux cannot find what the update asks for: invalid chart reference: failed to get chart version for remote reference: no 'redis' chart with version matching '99.1.0' found (87%)
    since 2026-12-20 16:23 UTC (10 days)
    who acts: workload owner
    next: fix the chart, the version, the branch or the path of helmrelease/shop/redis that the message names, or publish it in the source. If Git holds it, change it there, or revert the last change of it
    details: kubetective investigate helmrelease/redis -n shop

 5. WARNING  externalsecret/shop/shop-11
    12 externalsecrets.external-secrets.io are not ready (SecretSyncedError): could not get secret data from provider: AccessDeniedException
    the first one since 2026-12-29 10:12 UTC (30 hours)
    such as externalsecret/shop/shop-11, externalsecret/shop/shop-10, externalsecret/shop/shop-09, externalsecret/shop/shop-08, externalsecret/shop/shop-07
    who acts: unclear
    next: read the status and the events of externalsecret/shop/shop-11, and correct what they name: kubectl describe externalsecrets.external-secrets.io shop-11 -n shop. If they say too little, read the log of its operator
    details: kubectl describe externalsecrets.external-secrets.io shop-11 -n shop

 6. WARNING  kustomization/flux-system/tenants
    This update waits for kustomization/flux-system/infra, which is not ready (91%)
    since 2026-12-28 15:23 UTC (2 days)
    who acts: unclear
    next: look at kustomization/flux-system/infra first: kubetective investigate kustomization/infra -n flux-system
    details: kubetective investigate kustomization/tenants -n flux-system

a scan never checks: Helm releases without Flux or Argo CD, volume usage, storage systems, TLS Secrets without cert-manager
```

One cause is one line. In the example the Kustomization `web` failed its health check, because
the pods of the Deployment `web` cannot start. So it is listed with the Deployment.

`next` is the first step of the investigation. `details` is the command for the rest.

#### What broken workloads have in common

One thing can break many workloads. When a scan finds something that they share, it says so
above the list. In this example a node is gone, a database is down, and `report` has nothing
to do with either:

```
$ kubetective scan
8 broken workload(s), 28 pods checked

What the broken workloads have in common:

  A. 3 of 8 broken workloads fail because service/prod/db is down
     behind it is deployment/prod/db, which is broken too
     healthy workloads that call it are not counted, because a scan does not look into them
     3 workloads: deployment/prod/billing, deployment/prod/invoices, deployment/prod/orders
     who acts: unclear
     next: look at service/prod/db first: kubetective investigate service/db -n prod

  B. 3 of 8 broken pods run on node node-4, and 0 of 20 healthy ones
     the node is not ready since 2026-12-30 14:48 UTC
     the facts of 3 of these workloads say: node node-4 is not ready: its kubelet stopped answering
     3 workloads: deployment/prod/cart, deployment/prod/mail, deployment/prod/search
     who acts: platform
     next: look at the node: kubetective investigate node/node-4

  1 problem(s) below belong to none of these
...
```

There are two kinds of groups. The JSON calls them `basis`:

| Basis | What it rests on |
|---|---|
| `verdict` | The facts of each workload name the same thing: a service that is down, a registry that does not answer, an image that does not exist, an admission webhook, a policy or a quota that refuses the pods, a volume that is full, a provisioner of volumes that does not run, a scheduler that looks at no pod, a ConfigMap or a Secret that does not exist or lacks a key, a LimitRange whose limit evicts the pods, or a node that is not ready, is under pressure or has a full disk |
| `comparison` | The broken pods share something that the healthy ones do not have: a node, a node pool, a zone, a storage class, or a deploy of Flux or Argo CD shortly before. The report calls it a common trait, not a proven cause |

A node is one group, whatever is wrong with it, and the next step is
[`kubetective investigate node/NAME`](#nodes). If only some of its workloads name the problem, the
group is a comparison, and a line says how many of them do.

A comparison needs at least three broken workloads. These rules keep a coincidence out:

- The numbers are always given for both sides. If more than half of the healthy pods have the
  trait too, there is no group.
- The trait must be far more common among broken pods, and the difference must be larger than
  chance explains. Ten pods of one Deployment count as one there.
- A workload whose own facts name another reason, such as a memory limit, stays outside.
  So does one that also fails on other nodes. A workload that
  loses one pod after the other counts as broken, also when only events tell about it. A full volume or a memory limit goes with the workload
  to the next node, so it is no reason to blame a node. A full disk of the node is one.
- A workload that failed by itself before its node did stays outside too, and keeps its own cause. It
  needs a fault that it has on every node: settings that keep its container from starting, an image that
  does not exist, a crash loop with exit codes, or its own limit. A pod that the kubelet names as the big consumer of its node
  is one too, and a pod that was only evicted is not. A pod that is only not ready stays with
  the node, however long ago that began. A node can break its pods first and stop to report later, and
  then its condition has the later time. An exit by SIGKILL or SIGTERM is no such fault either.
- The kubelet needs some minutes to notice a broken node. So the fault counts as earlier when it began 5
  minutes before that of the node. A container that never started because of its own settings needs no such
  margin. A crash loop makes a pod ready for a moment at each restart. So its age comes from its
  restarts, and from how long the kubelet waits before the next one.
- If the same pods share a node pool and a zone, the group names both. The numbers cannot tell
  them apart.
- Two different images that are missing in one registry are two problems.
- Pods that wait for the same scheduler, and that it has not looked at, are one problem. Pods for which it finds
  no room are not, because each of them can ask for something else.
- A failed pod whose [work is done](#pods-that-failed-earlier) is in none of the numbers.
- What is [too early to say](#too-early-to-say) counts for neither side. The group names it, because
  it may belong there a minute later.

Zones come from the label `topology.kubernetes.io/zone`. Node pools come from the labels of GKE,
EKS, AKS, Karpenter, eksctl, Gardener, DigitalOcean, Scaleway, IBM Cloud and Cluster API.
Workloads over the limit of `--max` count for a node, a zone, a pool, a storage class and a
deploy. They have no verdict of their own, and the group says how many there are.

#### Workloads that miss the same object

Several workloads can wait for one ConfigMap or Secret. That is one problem with one step:

```
  A. 4 of 4 broken workloads need ConfigMap common-env, which does not exist
     healthy workloads that use it are not counted, because a pod reads it only when it starts
     4 workloads: deployment/prod/checkout, deployment/prod/returns, deployment/prod/shipping, deployment/prod/vouchers
     who acts: workload owner
     next: create ConfigMap common-env in namespace prod, or correct the name in the workloads
```

- The name comes from the message of the kubelet. KubeTective never reads a Secret.
- The namespace is part of the name. The same name in two namespaces is two problems.
- Different missing keys of one object are one group, and the group lists the keys.
- When a failed update should bring the object, the group names that update, and it is the first step.
- When all of them belong to a deploy that came shortly before, a line says so.
- A workload can wait for the object and have a fault of its own. Then its entry has the line
  `it has another fault too`. If its own fault is the surer one, it is not in the group.

#### An autoscaler without its target

A Deployment gets a new name, and its HorizontalPodAutoscaler still names the old one. The pods are
healthy, so nobody notices that they never scale. A scan lists the autoscaler itself:

```
 1. WARNING  hpa/prod/shop
    HorizontalPodAutoscaler shop cannot scale: its target Deployment shop does not exist (92%)
    who acts: workload owner
    next: set scaleTargetRef of hpa/shop to a workload that exists, or bring Deployment shop back. deployment/shop-web has a similar name and no autoscaler
    details: kubetective investigate hpa/shop -n prod
```

- The controller of the autoscaler reports the fault, and KubeTective reads the Deployment or
  StatefulSet to confirm it. A target that was made less than 3 minutes ago is too early to say.
- The last sentence of the step is a hint and no cause. It is there only when exactly one Deployment
  or StatefulSet has a similar name and no other autoscaler scales it.
- A `kind` or `apiVersion` that the cluster does not have is named too. So is a kind without a number of
  replicas, such as a DaemonSet.
- Other kinds, such as a Rollout, are not read. The report then says that the controller did not find the
  target, and that nobody checked whether it exists. The same is true when the account may not read
  Deployments.
- `kubetective investigate deployment/shop` says that the Deployment does not exist, and names the
  autoscaler that still points to it.
- An autoscaler that only misses its metrics is listed under its workload, as before.

#### Too early to say

Much of what fails right after a deploy passes by itself. A scan waits a while before it calls
that a problem. Until then it names it, and it does not say that nothing is broken:

```
$ kubetective scan
too early to say whether something is broken: 1 thing(s) changed a moment ago (0 pods checked)

too early to say, scan again in some minutes: 1

  kustomization/flux-system/shop
    began to fail 1 minute ago, too early to say: The update was applied, and deployment/shop/web does not get healthy
    details: kubetective investigate kustomization/shop -n flux-system
...
```

| What | How long it may take |
|---|---|
| An update that failed and can pass, such as a timeout or a failed health check | 5 minutes |
| An update that is going in | Until Flux or Argo CD ends it. A sync of Argo CD that waits for something for 30 minutes is a problem |
| A custom resource that is not ready | 10 minutes, or one hour while its reason says that it starts |
| A custom resource whose operator reports an error, such as `Error`, `Failed` or `ReconcileError` | 3 minutes |
| A pod that is not ready | 1 minute. A workload with a pod that fails already is a problem, and so is a pod on a node that is not ready, unless the node joined less than 2 minutes ago |
| A pod whose startup probe still has time, or whose first readiness check is not due yet | Until that time is over |
| A workload without pods, a load balancer without an address, an autoscaler without readings | A few minutes |
| A disruption budget that changed, and whose pods Kubernetes has not counted since. Only when one of them is on a cordoned node | 2 minutes. After that the budget blocks the drain, and the platform has to look at kube-controller-manager |
| A certificate that is not issued, or whose renewal is a little late | At least 10 minutes |
| A Job with a failed pod and tries left | Until 3 of its pods failed, or until 10 minutes after the first failure, whichever comes first. See [a Job that tries again](#pods-that-failed-earlier) |

- What does not pass by itself gets no such time. It is a problem at once. Examples are a release
  that was rolled back, a field that cannot change, a build error, a missing branch, and a sync that
  ended with `Failed`.
- Nothing is posted for this list alone, and `--state` does not remember it. A scan that finds
  the same thing later reports it as a new problem.
- The list does not change the exit code. The text shows ten, and `--format=json` has all of them
  in `too_early`.
- A [group](#what-broken-workloads-have-in-common) does not count these workloads. It names the ones
  that share its node, its registry or its deploy.
- A pod that is shutting down, a Job that waits in a queue and a new route are not in the list.

`investigate` does the same. A pod within its startup probe has the status `STARTING` and no owner.
The report says how much time is left, and whether pods of the old version serve. When the time is
over, or when the kubelet stopped the container because of the probe, it is a fault. A rollout within its
`progressDeadlineSeconds` is `STARTING` too, but only when nothing else in it fails.

#### Pods that failed earlier

A pod in the phase `Failed` never runs again, and it stays in the list for a long time. It is a
problem only while its work is missing.

| Owner of the failed pod | What a scan says |
|---|---|
| A Job that is complete, or a CronJob whose later run worked | Nothing |
| A Job that was deleted | Nothing |
| A Job that has tries left | First [too early to say](#too-early-to-say), then a problem |
| A Job that failed, or an indexed Job with an index that has no tries left | A problem |
| A Deployment, StatefulSet or DaemonSet with all replicas ready | Nothing, unless its pods keep failing |
| The same with a replica missing, or with a rollout that is not through | A problem |

This covers pods that were evicted or preempted, and pods of a node that was shut down.
`investigate` on the Job or the workload says the same, with a note that names the failed pods.
Investigate the pod itself to see why it failed.

Of the failed pods of one workload, `investigate` reads the newest 3 and the oldest in full, with
their logs. The oldest one often has the cause, such as the first worker of a Job that ran out of memory.
Of the others it takes the exit codes, the reasons and the limits, and all of them count. When something is
broken, the report says so, for example `NOT CHECKED: 83 of 87 failed pods in full`.

When a node ended the pod, and the node is still not ready or still under pressure, a scan keeps the
node in the report. The workload runs elsewhere, but the next pod can fail in the same way:

```
$ kubetective scan
no workload is broken, but 1 node(s) have a problem (3 pods checked)
node node-a reports DiskPressure now, and pods of 1 workload(s) ended there: deployment/prod/web. Their work is done or goes on without these pods. Next: kubetective investigate node/node-a
...
```

`investigate` on the workload says that it has no fault, and names the failed pods and the node in its
note. `investigate node/node-a` has the cause. Only pods that the node ended stand there: it was short
of something, it shut down, or it was lost. A pod that went over its own limit is not one of them, and
neither is one that was preempted or drained.

When the node is well again, both say nothing about it. There is one exception. When a node evicted pods of 3 or
more workloads in the last 30 minutes (`--since`), `scan` still has a line about that node.

A workload that nobody wants to run has no next pod. So failed pods are no problem when the workload is scaled
to 0 or deleted, or when its Job is suspended. `investigate` says that it is scaled to 0 or suspended.

A program that ends with exit code 0 when its node evicts it leaves the phase `Succeeded`. Such a pod is
treated like a failed one, but not when it belongs to a Job. So several of them, one after the other, are a
problem, and a single one is a leftover. Often only the event `Evicted` says why such a pod ended. A cluster keeps
events for one hour by default, so an older one does not count.

When a live pod of a workload is on a dead node, the node is the cause. If other pods of it were evicted one after
the other because of their own limit, a line `NOTE` says so, and `scan` adds it to the cause. That goes on when the
node is back.

**A Job that tries again.** `backoffLimit` can be 100, and the pause between two tries grows to 6
minutes. So a scan does not wait for the last try:

- Without a success, it is a problem from 3 failed pods on, or 10 minutes after the first failure,
  whichever comes first.
- When some pods of the Job worked, both have to be true, counted from the last success. Single pods of a big
  Job may fail.
- A try that runs for more than 10 minutes, and longer than each failed one, gets its time. It is past
  the point where the others failed.
- A Job that worked in the end is nothing to report, however many pods failed on the way.

**Pods that keep failing.** A workload without a readiness probe is ready as soon as its new pod
runs, even when each pod is evicted seconds later. That is a problem while it goes on. It counts
when all of this is true:

- The replacements fail too. At least 3 pods failed one after the other in the last 30 minutes, each created
  after the one before it had failed. The last one failed in the last 10 minutes. So a workload with one
  replica that loses a pod every 10 minutes or more often is always found. When several replicas fail
  together, it takes three such rounds.
- They were evicted, whoever caused that, or their container ended with an error.
- They are of a version that still runs. After a rollout that fixes it, the old ones do not count.

`scan` and `investigate` then name the cause, and say how many failed and that the workload is ready
for now:

```
 1. HIGH     deployment/prod/own  (13/14 pods failed, ready for now)
    Storage limit exceeded: the pod used more ephemeral storage than its limit and was evicted. 13 pods of deployment/prod/own failed like this in the last 30 minutes, the last one less than a minute ago. All replicas are ready for now, and the next pod can fail the same way (87%)
```

**One now and then.** A workload that loses a pod every 16 minutes never has 3 in half an hour. It is a
WARNING when at least 5 pods failed one after the other in 3 hours or more, at least once a day on average,
and the last one is not older than two such pauses. This needs the failed pods to be still there.

**When the node ran out of something**, the cause says so and quotes the kubelet. The kubelet names each
container that uses more than its request, also small ones. So who acts is `unclear`, unless a container
used more than its request by at least the amount that the node has to keep free. Then it is the
`workload owner`:

```
 1. HIGH     deployment/prod/own  (5/6 pods failed, ready for now)
    Node ran out of memory and evicted the pod, which used much more than it asked for. The kubelet says: "Container app was using 14Gi, request is 0, has larger consumption of memory". 5 pods of deployment/prod/own failed like this in the last 30 minutes, the last one 2 minutes ago. All replicas are ready for now, and the next pod can fail the same way (87%)
    who acts: workload owner
    next: find out why container app uses 14Gi, and give it a memory request and limit that fit (its request is 0)
```

**Replicas that fail together** are not a loop. A node under pressure can evict 10 replicas of a workload in
one minute. When the next ones work, that is over, and only `investigate` mentions it in a note. The same
goes for a second round, because the next node can be full too.

When one node evicted pods of 3 workloads or more in the window of the scan, a note names the node and the
workloads. Each node has one line. If the node still has its problem, that line says so too. If the node is
what [broken workloads have in common](#what-broken-workloads-have-in-common), the evictions stand there.

**StatefulSets and DaemonSets.** Their controllers delete a failed pod before they make the next one.
Only events tell about it: `RecreatingFailedPod`, `FailedDaemonPod` and `Evicted`. The rules above are
the same, with these limits:

- A cluster keeps events for one hour by default. So a loss now and then is not found here, only a loop.
- An event does not say when the pod was created. Failures count as one after the other when they are of the
  same pod of a StatefulSet, or of a DaemonSet on the same node.
- The count is the least it can be, because Kubernetes drops events when there are many.
- Only an eviction says why the pod failed. Without one, the cause is `unknown`, and only failures of the
  same pod or on the same node count.
- The account needs the right to list events. Without it the scan says that it did not read them.

These do not count, however often they happen: pods that were preempted, pods on a node that was shut
down or lost, and pods that a node rejected before they ran.

#### Failed updates

An update can fail for days while the old pods still run. Nothing looks broken then.

| What Flux or Argo CD says | What the scan does |
|---|---|
| A Kustomization or HelmRelease is not ready for more than 5 minutes | A problem. Before that it is [too early to say](#too-early-to-say) |
| It failed in a way that does not pass, such as a rollback, a build error or a field that cannot change | A problem at once |
| A hook of the update failed, such as a `PreSync` Job of Argo CD or a `pre-upgrade` Job of Helm | One problem, the Job. It names the update |
| Its source or its chart cannot be fetched | A problem of the source. The updates that wait for it are listed with it. A chart of a HelmRelease counts as the HelmRelease |
| It waits for another update (`dependsOn`) | A problem at the end of the list, behind the one it waits for |
| The sync of an Application failed, or Argo CD cannot compare it | A problem |
| `OutOfSync` with automated sync, and Git has a revision that Argo CD did not try | A note with the time of the last sync. The app differs from Git since some time after that. A sync window of the project is one possible reason |
| `OutOfSync` without automated sync, or only objects to prune | Nothing |
| `OutOfSync` with the newest revision applied | A note. Something in the cluster changes the object back |
| Degraded | Listed with the broken workload that the Application manages. Without one it is a note |
| Suspended | A note |

- An update is listed with a broken workload only if it manages that workload and failed while
  it waited for it. A build error or a refused manifest is a line of its own, because the
  workload did not cause it.
- A pod can wait for a ConfigMap that a failed update should have brought. Then the pod is
  listed with the update.
- With `-n`, a scan also reads the updates in `flux-system` and the Applications everywhere, and
  keeps those that manage something in the namespace.

`kubetective investigate kustomization/apps -n flux-system` says why it failed. The short names
of `kubectl` work too, such as `ks/apps`, `hr/redis` and `app/shop`. The cause comes from the
message of the controller, and the message is in the evidence. A message that KubeTective does
not know is shown as it is, and who acts is `unclear`. An investigation of a workload that the
update should have changed names the [same cause](#flux-and-argo-cd).

A long message is cut in the middle, and `…` marks the place. It keeps the start and the end,
because the reason stands at the end. When the message names the field that the API server does
not accept, the next step names the field, the object and the value:

```
next: fix spec.type of service/newsletter/newsletter-podinfo. The API server does not accept "loadbalancer"
```

If the fix is in the manifests, the next step says to change them in Git. A change in the cluster
does not last. When the controller tells which revision fails, the next step names it.

**Helm without Flux or Argo CD is not covered.** Helm keeps the state of a release in a Secret,
and KubeTective never reads Secrets. `helm list -A --failed --pending` shows these releases.

#### Custom resources

Operators write into `status.conditions` whether an object works. A scan lists the custom
resources and reports the ones that have been not ready for more than 10 minutes, or that report an
error for more than 3 minutes. Younger ones are
[too early to say](#too-early-to-say).

| Status | Condition types |
|---|---|
| A problem when `False` | `Ready`, `Available`, `Healthy`, `Synced`, `Reconciled`, `ResourcesApplied`, `ResourcesHealthy`, `AllMembersReady`, `BackupReady`, and `ReconcileSuccess`, `ClusterAvailable` and `AllReplicasReady` of RabbitMQ |
| A problem when `True` | `Error`, `Failed`, `Failure`, `Degraded`, `Stalled`, and every type that ends with one of these words, such as `ReconcileError`. Also `NotReady` and `InvalidSpec` |

Capital and small letters are the same, so `error` of Percona counts. Percona keeps the conditions of
earlier states at `True`. Only the one that `status.state` names counts there. An object that stays in
`initializing` for more than one hour after an error, and was not ready in between, is a problem with that error.

Everything else is left alone, because `False` is often the good answer, such as for
`Progressing`. A type that names a phase, such as `initializing`, or that turns the meaning around,
such as `NoError`, is no problem. `Unknown` is no problem either. You can
[change the list](configuration.md#custom-resources-in-a-scan).

Some operators write no such condition, only a word in `status.phase`, `state`, `status`, `health`
or `PostgresClusterStatus`. A scan reads it when no condition says whether the object works.

- A phase counts when its first or last word is `Failed`, `Error`, `Failure` or a word like
  these, such as `UpdateFailed`. `CrashLoopBackOff` counts, and `red` counts for `health`.
- `NoError`, `FailedOver` and `RecoveringFromFailure` do not count. An old `lastError` next to the phase
  `Running` does not count either.
- An object that ran once and failed, such as a backup, is listed for a day after its end.

When the message says that the account of the operator lacks a right, who acts is `cluster setup`,
and the next step names the account and the right. This works for AWS, Google Cloud, Azure and
Kubernetes. Without the name of an account it is `unclear`.

- Objects of one kind with the same reason are one line, with a count, up to five names and the
  oldest time. The oldest one comes first.
- No line for objects that are switched off, such as a halted virtual machine, or a database with
  0 instances. The same goes for objects on standby, and for those that wait for an approval.
  A condition that says that the settings do not apply still counts.
- No line for objects that are finished, paused, suspended or being deleted. An object whose
  reason is a word such as `Creating` gets one hour.
- A reason that says the opposite is not taken for one of these. Examples are `ProvisioningFailed`,
  `UpdatingTimedOut`, `Incomplete`, `NotCompleted`, `PartiallySucceeded` and `SuspendFailed`.
- If a custom resource and one of its parts are both not ready, only the part is listed. A part
  that is not ready under a ready owner is not listed, such as an old Revision of Knative.
- If a broken workload belongs to the custom resource, it is listed with the workload.
- Kinds without a `status` subresource are not read. Gateway, HTTPRoute and Certificate are
  checked with the traffic from outside, and Flux and Argo CD as updates.

A list that the API server does not answer is asked for once per scan and not again for each
workload. A request ends after 75 seconds, and the read of a log after 15 seconds. The scan then
names what is missing.

A scan stops after 2000 objects of one kind, 10000 objects in total or 20 seconds. It says so
when that happens. It asks for at most 8 kinds at the same time.

[deploy/rbac.yaml](../deploy/rbac.yaml) grants no custom resources, because it cannot know your
operators. [deploy/rbac-custom-resources.yaml](../deploy/rbac-custom-resources.yaml) is an
example that you can fit to them. What the account may not read is one line of the scan.

#### Restarted once

A container can crash, start again and work since then. Nothing is broken then, so it is no
problem of the scan, however often it restarted. What counts is how long it is ready since the last
crash. It gets a line below the problems:

```
$ kubetective scan
nothing is broken (1 pods checked)

restarted, and not broken now: 1 workload(s):

  deployment/prod/once
    Container app of pod/prod/once-abc12-x1 restarted once, 4 minutes ago (Error, exit code 1). It runs and is ready since then. Before that it logged: "ERROR: first start"
    details: kubetective investigate deployment/once -n prod
...
```

| The container | What the scan says |
|---|---|
| Is not ready, waits for its next start, or is up for less than a minute | Broken |
| Restarted once, or is ready for 10 minutes or more | A line, INFO |
| Restarted twice or more, and is ready for less than 10 minutes | A line, WARNING: `recovered 4 minutes ago, after 3 restarts`. Kubernetes waits up to 5 minutes between two starts, so this can be a crash loop between two crashes |
| Restarted 5 times or more in the life of a pod that is 3 hours old or older, and at least once a day on average | A line, WARNING: `restarted 70 times in 3 days`. It has who acts and a next step |

- With a WARNING in this list, the first line does not say that nothing is broken:

```
nothing fails right now, but 2 workload(s) crashed more than once and can fail again (4 pods checked)
```

- When the containers of a node end at the same time, the node or its container runtime restarted.
  All pods that crashed within 5 minutes of it and are ready again are one line. A crash for lack of
  memory keeps its own line. One pod is enough when the node says that it was not ready then.
  `investigate node/NAME` says the same in a NOTE, and `changes` lists a new boot that the kubelet
  reported.

```
node node-a, or only its container runtime, restarted at 2026-12-30 16:39 UTC (9 minutes ago). It is ready again since 16:40 UTC. 2 workload(s) on it restarted with it and are ready again: deployment/prod/dns, deployment/prod/kindnet. Next: kubetective investigate node/node-a
```

- If something around it is still broken, it is a problem with the severity WARNING. An example is
  a service that it needs and that has no endpoints.
- They are no members of a [group](#what-broken-workloads-have-in-common), and they do not count as
  healthy pods in its numbers. A group about a node says how many workloads there restarted and are
  ready again. If many of them ran on one node and few elsewhere, a note names that node.
- The scan investigates and shows five of these workloads. It posts to Slack only for
  one that restarts again and again. With `--state` a crash loop that pauses is not new after that.
- `investigate` says the same in a NOTE. When it knows the cause, such as an OOM kill, it names the
  cause with the severity WARNING.

### Risks

A scan also lists what is not broken and can still hurt. This list is below what is broken:

```
$ kubetective scan
nothing is broken (1 pods checked)

2 risks, apart from what is broken:

  [high] validatingwebhookconfiguration/policy-guard
    Webhook check.policy.example.com cannot answer: its Service policy/hook has no ready endpoints (it has no pods). New pods that it matches are refused, because its failurePolicy is Fail.
    It matches CREATE, UPDATE of pods, in 2 of 2 namespaces. It also matches the pods of its own Service, so they cannot come back by themselves.
    who acts: cluster setup
    next: repair service/policy/hook first. Do not delete the webhook, because then nothing checks what it protects
    check: kubectl get endpointslices -l kubernetes.io/service-name=hook -n policy

  [low] certificate/prod/web
    Certificate web expires on 2026-10-21 12:00 UTC, in 20 days, and its renewal is 10 days late.
    3 attempt(s) to renew it failed. No Ingress or Gateway in its namespace uses it, as far as this account can see. Something else can.
    who acts: unclear
    next: read why cert-manager does not renew Certificate web: kubectl describe certificates.cert-manager.io web -n prod
    check: kubectl get certificates.cert-manager.io web -n prod

a scan never checks: Helm releases without Flux or Argo CD, volume usage, storage systems, TLS Secrets without cert-manager
```

A risk is never counted as broken, and it does not change the exit code. `high` needs a look
today, `low` can wait, and `note` is only good to know. The text shows ten risks, and
`--format=json` has all of them. With `--state` a known risk is not repeated. It comes back when
it gets more urgent. `--slack` posts for a new risk that is `high` or `low`, not for a note.

**Webhooks that cannot answer.** The API server asks admission webhooks before it creates or
changes an object. With `failurePolicy: Fail`, which is the default, it refuses the object when
the webhook does not answer. If a policy engine crashes, a whole cluster can stop making pods, and
the policy engine can block its own pods too. A scan reports a webhook when

- its Service does not exist or has no ready endpoints. Pods younger than a minute may still start.
- the CA certificate in its configuration expired, or the cert-manager Certificate that the
  annotation `cert-manager.io/inject-ca-from` names.

It is `high` when the webhook matches new pods, the workloads that make them, or the leases of
the nodes. It is `low` when it matches something else, or no namespace. With
`failurePolicy: Ignore` it is a `note`, because nothing is refused, but each request can wait for
the timeout. The report shows the rules and selectors. It does not evaluate
`matchConditions`, it only says that there are some.

When pods are refused already, `scan` and `investigate` name the webhook, its configuration and
its Service as the cause. An update that the webhook stops is listed as a
[failed update](#failed-updates), and the risk counts it.

What is behind the Service can be in the list of the same scan. It can be a workload that crashes,
or the custom resource that an operator made the Service for. The next step then names it:

```
    next: repair policyserver/policy/main first, which is in the list above. Do not delete the webhook, because then nothing checks what it protects
```

Repair the Service first. If that takes too long, a person who may change the cluster can set
`failurePolicy: Ignore` for that one webhook. Until you set it back, nothing checks or changes the
objects that it matches. Pods can then start that break your policies, or that miss an injected
sidecar. Deleting the webhook has the same effect, and it is harder to undo.

Not seen: a webhook with a `url` instead of a Service, a webhook whose Service has no selector and
no Endpoints object (its addresses can be in an EndpointSlice, which is not read), a webhook whose pods are ready but answer with
an error, and an expired certificate that the webhook itself serves, when cert-manager does not
manage it. If the API server names one of these problems in an event, the investigation
shows it.

**Certificates that are not renewed.** For each Certificate of cert-manager a scan compares the
time with `status.renewalTime`. It reports a certificate when

- the renewal is late by more than 5% of the life of the certificate. That is at least ten minutes
  and at most a day.
- the renewal is due and attempts to renew it failed.
- it has no time for a renewal, and little of its life is left.
- its renewal is due and its issuer does not exist.
- it expired or was never issued, and no Ingress or Gateway uses it. If one does, it is in the list
  of what is broken.

For such a certificate the scan reads the Issuer or ClusterIssuer that it names, and its newest
CertificateRequest. An issuer that does not exist or is not ready becomes the reason and the next
step:

```
  [low] certificate/mail-gw/mail-gw
    Certificate mail-gw expires on 2026-12-30 17:06 UTC, in 44 minutes, and its renewal is 14 minutes late.
    Its issuer clusterissuer/internal does not exist. No Ingress or Gateway in its namespace uses it, as far as this account can see. Something else can.
    who acts: cluster setup
    next: create clusterissuer/internal again, or name an issuer that exists in Certificate mail-gw
    check: kubectl get certificates.cert-manager.io mail-gw -n mail-gw
```

This needs the right to `get` issuers and clusterissuers, and to `list` certificaterequests in
`cert-manager.io`. A Role for one namespace cannot give the right for a ClusterIssuer. The risk then says
that nobody checked the issuer. Issuers of other projects, with another API group, are not read.

It is `high` when less than 10% of its life is left. Of a certificate for 90 days that is 9 days.
Of a certificate for 24 hours it is 2.4 hours. Change it with
[`certificate_percent`](configuration.md#settings-file). A certificate that waits for its renewal
is never reported, however little is left. `kubetective investigate certificate/web` explains one
certificate, with the message of cert-manager and with the Ingresses and Gateways that use it.

A TLS Secret that cert-manager does not manage is not checked. Its expiry is only in the Secret, and
KubeTective never reads Secrets.

### Before an upgrade

`kubetective upgrade-check` says what will happen when the nodes are drained one after the other, as
an upgrade does. It drains and evicts nothing.

```
$ kubetective upgrade-check
cluster: 3 node(s), and 6 pod(s) that a drain moves. Kubernetes v1.34.2, checked for an upgrade to 1.35
1 thing(s) will stop a drain, and 2 more will hurt

BLOCKS: the drain waits until somebody acts

 1. pdb/prod/web  [budget-never]
    Budget web never allows an eviction: minAvailable 2 needs 2 of 2 pods.
    on: node-a, node-b
    who acts: workload owner
    next: run one more replica than the budget needs, or let the budget allow one pod to go
    check: kubectl get pdb web -n prod

HURTS: the drain goes on, and something is lost, down or refused

 2. deployment/prod/search  [no-other-node]
    Pod search-6d4cf56db6-aaaaa fits on none of the 2 other node(s): other labels than it asks for (2). It waits until its node is back or a new one comes.
    on: node-c
    who acts: unclear
    next: add a node that has what the pod asks for, or change its rules
    check: kubectl get pod search-6d4cf56db6-aaaaa -n prod -o wide

 3. validatingwebhookconfiguration/guard  [webhook-one-node]
    Webhook check.guard.io has one pod behind Service prod/guard. While it moves, the new pods that the webhook matches are refused, because its failurePolicy is Fail.
    on: node-a
    who acts: cluster setup
    next: run a second replica on another node before the upgrade
    check: kubectl get endpointslices -l kubernetes.io/service-name=guard -n prod

NOTES
  - 2 workload(s) lose the content of an emptyDir: deployment/prod/api, deployment/prod/web
  - All 2 ready pods of deployment/prod/api are on nodes that are drained, and no budget holds them. Nothing waits until a moved pod is ready, so all of them can be down at once
  - 2 workload(s) with one pod that no budget holds are down while it moves: deployment/prod/guard, deployment/prod/search

NOT CHECKED
  ! metrics of the API server (they were not read): deprecated API versions that are still used

assumed: one node is drained at a time, and it is back before the next one
never checked: pod affinity and topology spread constraints, whether a cluster autoscaler adds a node, webhooks that call a URL or a Service without a selector, what your provider does when a drain takes too long, manifests in Git or Helm that name an old API version, custom resources and their operators
```

`kubetective upgrade-check node/worker-1` checks one node, and `--selector pool=general` checks a
pool. `--to 1.36` names the version after the upgrade. Without it that is the next minor version.

`blocks` means that the drain waits until somebody acts. `hurts` means that it goes on, and that
something is lost, down or refused. `note` is good to know.

| Kind | Level | What it finds |
|---|---|---|
| `budget-never` | blocks | A budget that needs all of its pods, such as `maxUnavailable: 0` |
| `budget-broken` | blocks | A budget without room, because its pods are not healthy |
| `budget-cannot-count` | blocks | A budget whose pods Kubernetes cannot count. With `maxUnavailable` or a percentage it counts the replicas of controllers, so pods without one can never be evicted |
| `budget-not-counted` | blocks | A budget whose status is older than the budget or its pods. It allows nothing until Kubernetes has counted them. That takes seconds. After 2 minutes kube-controller-manager is the thing to look at, and not the workload |
| `budget-full` | blocks | A budget that is used up right now, or that waits for pods that still start |
| `budget-twice` | blocks | Two budgets for one pod. Kubernetes evicts no such pod. It updates only one of the two, so the numbers of the other mean nothing and are not shown |
| `budget-runs-out` | blocks | A budget that allows fewer evictions than it has pods that fit nowhere else |
| `pod-does-not-end` | blocks | A pod that does not finish its deletion |
| `node-not-ready` | blocks, hurts | A node that does not answer blocks. One that says it is not ready hurts |
| `webhook-down` | blocks, hurts | A webhook that refuses when it does not answer, and that has no ready pod or no Service. It blocks when it is asked for evictions. It hurts when it is asked for new pods, because evicted pods do not come back |
| `webhook-one-node` | hurts | The same webhook, when it runs and all of its pods are on one node |
| `all-on-one-node` | hurts | All ready pods of a workload are on one node, and no budget holds them. Left out when `only-node` says it for the whole node |
| `no-controller` | hurts | Pods that nothing makes again |
| `no-other-node` | hurts, note | A pod that fits on no other node. A note when it can push out a pod with a lower priority |
| `not-enough-room` | hurts | The pods of a node ask for more than the other nodes have left |
| `only-node` | hurts | No other node is ready and open |
| `local-volume` | hurts | Volumes that exist on one node only |
| `host-path` | hurts | Directories of the node that a pod can write to |
| `volume-stuck` | hurts | A volume that does not attach or detach |
| `kubelet-too-old` | hurts | A kubelet that is too old for the next API server. Virtual nodes do not count |
| `long-termination` | hurts, note | A termination time of an hour or more. A note from 10 minutes on |
| `deprecated-api` | hurts, note | Somebody asks for an API version that goes. A note when it stays for this upgrade. `endpoints` in v1 is there on every cluster since 1.33, because Kubernetes asks for it too. Nothing is to do for it |
| `deprecated-api-hint` | note | A client wrote an object in such a version |
| `single-replica` | note | One pod that no budget holds |
| `no-budget` | note | Several pods on nodes that are drained, and no budget. Nothing waits until a moved pod is ready |
| `empty-dir` | note | An emptyDir, which is lost with its pod |
| `host-path-read` | note | Files of the node that a pod reads |
| `pod-finalizer` | note | Finalizers of pods |
| `volumes-move` | note | Volumes that have to detach and attach again |
| `node-cordoned` | note | A node that is cordoned already |

- A pod that is not ready has a rule of its own. Kubernetes lets it go past a full budget only when the
  budget needs at least one healthy pod and has enough of them, or when its
  `unhealthyPodEvictionPolicy` is `AlwaysAllow`. One replica that is not ready with
  `maxUnavailable: 1` therefore blocks the drain.
- The check counts the ready pods of a budget itself. When its status says that pods are not healthy and
  they are ready, the status is old, and no pod needs a repair.
- When something that matters could not be read, the second line says that the answer is not complete.
  The same is true when a deadline ends the comparison of pods and nodes.
- A pod fits on a node if the labels, the node affinity, the taints, the host ports, the required
  anti-affinity, the zone of its volume and the free requests allow it. The check compares each pod
  alone. For all pods of a node it only compares the sums of CPU and memory.
- It does not play the upgrade through. The last line of the answer lists what it never checks. No
  finding is no promise.
- `who acts` is `unclear` more often than in an investigation, because nothing is broken yet.
- `who acts` names the workload owner only for what is in the objects of the workload, such as the
  numbers of its budget or a missing controller.
- The commands in the text carry `--context` or `--kubeconfig` when a plain one would ask another
  cluster. JSON and Markdown keep the plain commands.
- Two levels stand in full in the text. The notes are one line for each kind, and `--format=json`
  has all of them.

**API versions that go away.** The API server counts requests for deprecated versions in its
metric `apiserver_requested_deprecated_apis`. The check reads it when the account may `get` the path
`/metrics`. [deploy/rbac.yaml](../deploy/rbac.yaml) has that rule as a comment, because it is not
needed for anything else. The metric does not name the client. It starts at zero with each API
server, so an empty list proves little. Without the metric the check says that it did not look. On a
cluster older than 1.26 it then gives a hint: the version in which a client last wrote a budget, an
HPA or a CronJob.

**In a pipeline.** `--exit-code` returns 2 when something blocks, and `--exit-code=hurts` also when
something hurts. It returns 3 when the check failed, or when it could not read something that can
reach that level. A missing right to read the metrics of the API server does not count. Without the
flag the exit code is 0.

The check reads the whole cluster: nodes, pods, budgets, persistent volumes, volume attachments,
webhook configurations and their Services, and the labels of namespaces when a webhook selects by them. An account for one namespace cannot use it.

### What changed

`kubetective changes` lists what changed in the cluster in the last three hours, the newest first:

```
$ kubetective changes
7 change(s) in the cluster from 2026-10-01 09:00 to 2026-10-01 12:00 UTC, newest first
This is a list and no verdict. A change before a failure is not always its cause.

10-01 11:46  node/node-1
             cordoned, so no new pods go there
10-01 11:38  deployment/prod/orders
             scaled from 3 to 1 replicas
10-01 11:34  networkpolicy/prod/default-deny
             created (by kubectl-client-side-apply)
10-01 11:30  application/argocd/shop
             synced revision 9f2c1a7d
10-01 11:30  deployment/prod/web
             new version, revision 3: image of app: registry.example.com/web:2 to registry.example.com/web:3, env DB_URL of app (by argocd-controller)
10-01 11:05  statefulset/prod/db
             hint: went back to an older version, now revision 3: image of app: db:16.5 to db:16.4. The time is that of the last write to this version, so it was then or before (by kubectl)
10-01 10:25  validatingwebhookconfiguration/policy
             hint: edited, and what changed is not recorded (by cainjector)

changes that may belong here, but the time is not known:
  - daemonset/prod/agent
    went back to an older version, now revision 7: image of app: agent:1.9 to agent:1.8. When is not known, only that it was after 2026-09-30 12:00 UTC

what this list cannot show:
  - events live about one hour, and Kubernetes combines or drops them when an object has many, so scaling by hand, cordons and deletions before that can be missing
  - changes of the values in ConfigMaps and Secrets are never read
  - an update that leaves no new version, no event and no time is invisible, and so is an earlier one when the same manager changed the object again
  - a deletion is only seen when an event names it
  - Helm releases without Flux or Argo CD are not named, only the new versions of their workloads
  - a workload keeps only its last versions, and Flux and Argo CD keep only their last syncs, so older ones can be missing
  - a version keeps only its last number, so of several rollbacks to the same version only the last one is seen
  - a scaling by hand during a rollout looks like a part of it, and is seldom shown
  - between two versions, images, CPU and memory, variables, commands, probes, ports, volumes, container security, scheduling rules and the service account are compared. Other fields are not named
  - of a node, only joining, leaving, restarts and cordons are read, not its labels, its other taints or its version
  - other kinds are not read, such as Services, Ingresses, Jobs, CronJobs, PodDisruptionBudgets, RBAC, volumes, limit ranges, admission policies and namespaces
```

`--since=24h` looks further back, up to 30 days. `-n prod` lists one namespace. `--around=11:36 --since=3m`
lists what changed before and after a time, from old to new:

```
2 change(s) in the cluster from 2026-10-01 11:33 to 2026-10-01 11:39 UTC, oldest first
This is a list and no verdict. A change before a failure is not always its cause.

10-01 11:34  networkpolicy/prod/default-deny
             created (by kubectl-client-side-apply)
10-01 11:36  ---- the time you asked for ----
10-01 11:38  deployment/prod/orders
             scaled from 3 to 1 replicas
...
```

| What | Where it comes from |
|---|---|
| New versions of Deployments, StatefulSets and DaemonSets, and what differs | ReplicaSets and ControllerRevisions. A variable is named without its value |
| A Deployment that went back to an old version | The scale event, because the old ReplicaSet keeps its age |
| A StatefulSet or DaemonSet that went back to an old version | The ControllerRevision in use is older than the one before it. The time is that of the last write to it |
| Syncs of Flux and Argo CD | Their status. The revision is there only when it is certain |
| Scaling | Events, and the last scale time of a HorizontalPodAutoscaler |
| Nodes that joined, left, restarted or were cordoned | Creation time, events and the time of the taint |
| Webhooks, network policies, quotas, custom resource definitions | Creation time and the times of the field managers |
| Deleted workloads | An event about an object that is not there any more |

- **A hint** is not certain. Kubernetes keeps the last time at which each field manager changed an
  object, and not what changed.
- **`by`** is a field manager. It is named only when it owns the part that changed, for example the pod
  template, and when no other manager can have done it. Without that proof the name is missing.
  A scaling mostly has no name. Kubernetes notes that `kubectl scale` set the number of pods, but in
  current versions not when (seen with 1.36).
- **A field manager can have the name of a person.** The terminal and `--format=json` show every name on
  your machine. Slack, Markdown, the REST API, the web console and the MCP tool name only known tools
  such as `kubectl`, `helm` and Argo CD. For all others they say `a manager that is not named here`.
- **Scaling** means the size of the whole Deployment. An event about one ReplicaSet during a rollout is
  not shown as scaling.
- **What differs** is the difference to the version with the next lower number. When that version is
  gone, the line says that the change is not known.
- When a kind could not be read, or when no change was found, a sentence above the list says that this
  proves nothing.
- **Many events of one object.** After about ten different events, Kubernetes combines the later ones. It
  keeps the text and the time of the last one, and counts the others. The list has the last one. Below the
  list it says how many are lost, and between which times they were.
- **A rollout that began before the window** has a line when it still went on or ended in the window. That
  also comes from the status of the Deployment, so it does not need an event.
- **A scaling soon after a rollout** can be a part of it. When nothing proves one or the other, the line is
  a hint and says so. With the strategy `Recreate`, the step to 0 pods before a new version belongs to that
  version.
- **A rollback without a time** is not in the list of changes. It comes below it, with the limits that
  are known. It can be older than the window. One that is certainly outside of the window is left out.
- Nodes, webhooks and custom resource definitions belong to the whole cluster. A list of one
  namespace does not have them.
- All times are UTC. `--around` also takes `"2026-10-01 11:36"` or a time with a zone.
- A page has 50 changes. `--limit` goes up to 500, and `--page` shows the next page with the same window.
- 20000 objects of a kind are read at most. The list says so when there are more.
- A kind that your account may not read is named, and the rest of the list is still there.
- `--slack` also posts the list to the channel of the [alerts](alerts.md).

Use `investigate` for a cause. It compares the changes with the facts of the failure.

### In CI and in alerts

- The [GitHub Action](github-action.md) waits for a rollout. When it fails,
  it comments the cause and the commit on the pull request.
- [Alert integrations](alerts.md) take Alertmanager, Grafana, PagerDuty and
  Slack webhooks and answer in the alert's thread.

### On a schedule

`kubetective scan --state seen.json --slack` posts only the problems that an
earlier scan did not report. An update that fails for a new reason is not a new problem. It
is one again when it went in and its workload does not get healthy. [scheduled-scan.yaml](../deploy/scheduled-scan.yaml) runs
it every ten minutes in the cluster. It uses `-A`, so it fails when it may not read all
namespaces.

**After an update from v1.6.** A scan of v1.6 did not look for failed updates, custom resources and
risks. The first scan with the old file counts those that it finds as known, because they can be
weeks old. It posts one line that says how many there are:

```
this version also looks for failed updates, custom resources that are not ready, and risks. It found 30, 1 and 1 of them. They count as known from now on, because they can be old. To see them, scan once without --state
```

More evidence sources are optional. If a source is missing, the report lists
it under EVIDENCE GAPS.

```sh
kubetective investigate deployment/checkout -n prod \
  --prometheus-url http://localhost:9090 \
  --loki-url http://localhost:3100 \
  --git-repo ~/code/manifests
```

`--git-repo` is what links a failure to a commit. The commit is read, not only its
date: a memory limit that went from `1Gi` to `256Mi` right before an OOM kill counts for
the commit, and a commit that changed only a comment is not blamed. Manifests, Kustomize
files and Helm values work, Helm templates do not. Without `--git-repo`, the report still
lists what the last rollout of a Deployment changed: images, limits, probes and the
names of env variables, never their values.

### Flux and Argo CD

Flux and Argo CD are read from the cluster, without a flag. Only an object that manages the
target counts. An app of another team can be Degraded at the same time, and it does not show
up. A similar name or the same namespace is not enough. One of these is needed:

| Tool | Evidence |
|---|---|
| Argo CD | The Application lists the workload in `status.resources` |
| Argo CD | The workload has the annotation `argocd.argoproj.io/tracking-id` or the label `argocd.argoproj.io/instance`, and the resource list of the Application does not disagree |
| Flux | The workload has the labels `kustomize.toolkit.fluxcd.io/name` and `/namespace`, or the same two of `helm.toolkit.fluxcd.io` |
| Flux | The Kustomization or HelmRelease lists the workload in `status.inventory` |
| Flux | The workload belongs to the Helm release of the HelmRelease, by name and namespace |

- A pod is followed to its owners, such as a Deployment, a CronJob or the custom resource of an
  operator. An app that manages one of them counts.
- The Flux labels name one object, so it is found in any namespace. Without labels, only the
  namespace of the workload and `flux-system` are searched.
- The label `app.kubernetes.io/instance` alone does not count, because Helm charts set it too.
- An app that manages only a Service of the workload or a ConfigMap it uses is listed, but not
  blamed.
- For a namespace, only the apps of its broken workloads count.
- Two Applications can have the same name in two namespaces. A plain name in the annotation or
  label means the one in the namespace of Argo CD. An app that deploys to this cluster goes
  first. If it is still not clear which one is meant, none of them counts.

Bad health is not a cause. A workload that crashes makes its own app Degraded, and a health
check of Flux fails for the same reason. The report blames a change, so it looks for one:

| What the tool says about the workload | What it counts for |
|---|---|
| A sync or release ended at most 30 minutes before the failure, and the workload shows that it changed then | A cause |
| A sync or release ended at most 30 minutes before the failure, and nothing shows that the workload changed | A line under EVIDENCE GAPS, without advice to roll back |
| It is `OutOfSync`, and a rollout came shortly before the failure | A cause |
| It could not be applied | A hint, at most 70% |
| It is `OutOfSync`, and nothing else | A hint, at most 60% |
| The app is Degraded, Progressing or `OutOfSync` because of something else | Nothing |

- The times come from `status.operationState` and `status.history` of Argo CD, and from
  `status.history` of Flux. A sync that left the workload unchanged does not count.
- A new pod is no proof of a change, because a drain or a scale-up makes one too. "Synced" is
  none either: with server-side apply Argo CD says `serverside-applied` for every sync. The
  proof has to come from the workload, and the broken pod has to run that version:

| Workload | Proof |
|---|---|
| Deployment | Its current ReplicaSet was made during the deploy |
| StatefulSet, DaemonSet | Its current ControllerRevision was made during the deploy |
| CronJob | The failed run has another pod template than the run before it, and the deploy came between the two |
| Job | The Job was made during the deploy |

- The last sync that began before the version was made is the one that is named. A later sync,
  even seconds after it, is not. If two fit equally well, the report says "deployed a change".
- Flux keeps one history entry for the same manifests. When a newer commit changes none of them,
  the entry gets the name of that commit and keeps its old time. So one revision of a
  Kustomization is named only while the entry was reconciled once. After that there are two cases.
  If Flux last reconciled the entry before the failure, the report says "deployed revision
  main@sha1:9f2c1a7d or an earlier one with the same manifests". If Flux did so after the failure,
  the commit can be younger than the failure. Then the report says "deployed a change" with the
  time. That is the usual case when the pods fail as soon as they start.
- These changes leave no proof, so the report only gives the hint: a rollback to an old
  version, a changed ConfigMap or Secret, a CronJob with one run left, and ReplicaSets that may
  not be read. The hint looks like this:

```
! a hint, not a proven cause: Argo CD application shop deployed revision 9f2c1a7d 2 minutes before the failure. Nothing shows that it changed a [unverified-deploy]
```

- The record keeps the state of the workload itself as `workload_sync` and `workload_health`.
  Argo CD 3 leaves the health out, unless `controller.resource.health.persist` is on. The
  verdict does not depend on it.

A Kustomization, a HelmRelease or a sync of Argo CD can fail while the workload runs well. Then
the newest change did not arrive. That is no incident, but the short report has a HINT, and `--details` lists it under
EVIDENCE GAPS. `kubetective scan` lists the same failure as a [failed update](#failed-updates):

```
deployment/prod/b: INVESTIGATED, info

Nothing wrong was found.
HINT: the newest change of Flux Kustomization apps failed, so what runs can be
  older than what is in Git: The API server refuses deployment/prod/b of the
  update, because a field is not valid: Deployment/prod/b dry-run failed
  (Invalid): Deployment.apps "b" is invalid: spec.replicas: Invalid value: -1.
```

Argo CD can try a failed sync again for a long time. It counts as failed from the first retry on.
A failed sync of an app that is `Synced` again is not listed.

If Flux or Argo CD manages the workload, a rollback in the cluster may not last. The
advice is then to revert the change in Git, or to pause the sync first. If the facts name what to
change, such as a memory limit, the advice keeps that and says to change it in Git. `kubetective action` warns before and after a rollback:

```
WARNING: Argo CD application ssa manages deployment/ssaapp and can undo this. Revert revision c8d92185 in Git instead, or pause the sync first
```

If the account may not read these objects, the report says so under EVIDENCE GAPS:

```
! no permission to read applications.argoproj.io. Not checked: changes by Argo CD [permission]
```

A cluster without Flux and Argo CD shows nothing. The [cluster role](../deploy/rbac.yaml) has
the rights that are needed.

## What it detects

There are 39 analyzers:

- **Crashes:** OOM kills, crash loops, containers that cannot start, liveness and
  readiness probes, applications that need longer to start than a probe allows (only when
  the log stops in the middle of some work, else a closed port is named as the other reason). When a
  probe kills the container, the report quotes that probe, and for a timeout it says how many seconds
  the probe allows. A readiness probe never kills, so its event is not the reason. Also a
  config file from a ConfigMap that the program cannot read, a write to a read-only root file
  system, CPU throttling, failed Jobs and CronJobs, Jobs that their queue can never admit. A run that
  does not end, so that `Forbid` skips the runs after it or `Replace` stops each one, and a Job
  that a sidecar keeps alive. Some causes are named from the log: a denied
  permission (RBAC), a program for another CPU, and a GPU that is missing or full.
- **Pods that do not start:** image pulls, missing Secrets and ConfigMaps, blocked
  init containers, scheduling, PVC binding (with the provisioner that has to make the volume, and
  whether it runs), volumes that cannot be attached,
  network setup (CNI), suspended Jobs, Jobs that wait in a Kueue queue, and pods refused by a quota, a policy or a webhook.
  A webhook can fail in one way first and in another way later. The report takes the newest message. For
  a certificate that is not trusted, that expired or that has another name, it names the caBundle and the
  webhook configuration.
  For a pending pod it names the reason: a GPU that no node offers or that others
  use, a request larger than every node, a label, a taint, a cordoned node, a host port, a
  scheduling gate, or a volume that exists only on other nodes than the ones the pod asks for. When no scheduler has said anything about the pod for a minute, it says that,
  names `spec.schedulerName`, and looks at the pods of kube-scheduler. A volume claim that waits for the
  first pod that uses it (`WaitForFirstConsumer`) is no cause of its own then.
- **Rollouts:** a rollout that is paused, held by a partition or by the strategy `OnDelete`,
  or stopped by its first broken pod, for Deployments, StatefulSets and DaemonSets.
- **Drains:** a PodDisruptionBudget that lets no pod go from a cordoned node.
- **Operators:** a custom resource that is not ready, and the workload that waits for
  it. If the operator is down, it says so.
- **Nodes:** pressure, evictions, and nodes that stopped answering. For [one node](#nodes) also a
  cordon, a taint, a missing device, no room, versions that do not fit, volumes that hang at it, and
  pods that fail only there.
- **Disks:** [which disk is full](#disk-full): a claim, a volume in memory, the disk of the node, a
  quota, or none at all.
- **Services:** selectors and ports that match nothing, load balancers without an
  address, broken upstream services, calls to a port the service does not have, a `targetPort` that
  nobody listens on, a name that no Service has (with a similar one and the setting that holds the
  name), services
  whose workload is scaled to 0 (and [who did that on purpose](#paused-on-purpose)), HPA limits, autoscalers that cannot read their
  metric or [have no target](#an-autoscaler-without-its-target), readiness gates and DNS. When a probe fails without a message, the log can name the
  connection that does not work. The report names its address then. When the log cannot resolve a
  name, the pods of the cluster DNS are read too. A pod with `hostNetwork: true` and `dnsPolicy: ClusterFirst`
  asks the DNS of its node. When it cannot resolve a Service that exists, the report says that, and the next
  step is `ClusterFirstWithHostNet`.
- **Traffic from outside:** an Ingress, HTTPRoute or Gateway that points at a missing
  service, port or class, or that no controller accepts, and cert-manager certificates
  that expired, were never issued or are [not renewed](#risks).
- **Network policies:** a policy that blocks a call between two services, or DNS.
- **Failed updates:** Flux and Argo CD objects that did not go in, with the reason: a chart or
  a revision that does not exist, a login that is refused, values or manifests that are not
  valid, an object that the API server, a webhook or missing rights refuse, or a workload that
  does not get healthy.
- **Changes:** a configuration regression linked to a Git or GitOps commit.
- **Deletions:** pods and namespaces stuck in Terminating, also because an extension API
  of the cluster does not answer.

A workload that fails because of another one is reported that way. The engine
finds the services a pod calls in its probes, init containers, env values,
arguments and ConfigMaps, and follows them two steps. It keeps the name of the service,
never the value. The report also lists who calls the broken workload.

[Your own rules](rules.md) in YAML add causes that only exist in your clusters.

If nothing matches, the verdict is "Unknown" and the report lists what is
visibly broken.

Evidence comes from Kubernetes, Prometheus, Loki, Git, Flux and Argo CD.

KubeTective runs as a CLI, a `kubectl` plugin, a web console with a REST API (`serve`) or an MCP
server (`mcp`). Every investigation is saved as a JSONL record under
`~/.kubetective/incidents`, so it can be replayed or turned into a test case.

### Nodes

`kubetective investigate node/NAME` says why a node is not ready, or why it takes no pods although
it is ready. A node has no namespace, so `-n` does not matter.

```
$ kubetective investigate node/node-a
node/node-a: NODENOTUSABLE, high, 73%

CAUSE: Node node-a offers only 7 of its 8 nvidia.com/gpu
WHO ACTS: platform. The device, its driver and its plugin belong to the node.
FACTS:
  + nvidia.com/gpu: capacity 8, allocatable 7
  + the kubelet counts a device as allocatable only while its plugin calls it
    healthy
NEXT: check the device plugin for nvidia.com/gpu and the driver on node node-a:
  kubectl get pods -A --field-selector spec.nodeName=node-a
CHECK: kubectl get node node-a
NOT CHECKED: the log of the kubelet and the host
```

| What it finds | From what | Who acts |
|---|---|---|
| Not ready: the kubelet is silent, or the container runtime, the network plugin or the pod list (PLEG) fails | The condition `Ready`, the age of the lease, and events | platform |
| Pressure, or the kernel ended a process because the node had no memory | Conditions, and the event `SystemOOM` | unclear |
| Cordoned | `spec.unschedulable`, and which client set it when | platform |
| Being removed, or not set up yet | Taints of the cloud controller, the cluster autoscaler, Karpenter and agents | platform |
| A device is gone | Capacity against allocatable, for devices such as GPUs | platform |
| A device that the node does not list | Running pods on the node ask for it, and its capacity is 0 or it is not in the list | platform |
| Versions that do not fit | The kubelet is newer than the API server, or more than 3 minor versions older (2 before v1.25) | platform |
| Full | 98% of the CPU or memory is asked for, the most pods, or the most volumes that a driver allows | unclear |
| A volume that cannot be attached, or that does not detach for more than 6 minutes | VolumeAttachments | unclear |
| Pods that fail only on this node | At least two workloads fail here, and pods of the same version are ready on other nodes. For a DaemonSet one is enough | unclear |

- When a budget keeps pods on a cordoned node, the report names the budget, because it stops the
  drain. Two budgets for the same pod stop it too, even when both have room. Kubernetes evicts no pod
  that has more than one, so keep one of them. A scan and the report of the workload say the same.
- A budget that was made or changed less than 2 minutes ago, and that Kubernetes has not counted since,
  is no cause yet. The report names it under what was not checked. The same is true when a pod became
  ready less than 2 minutes ago and the budget does not know it yet. After that kube-controller-manager
  does not count, and more pods do not help.
- Pods that are not ready and younger than 60 seconds, pods within their startup probe or before their first
  readiness check, and volumes that detach for less than 6 minutes, are no fault yet. The report names them under what was not checked, so ask again a moment later.
- For 5 minutes after a node became ready, no pod on it is a reason to blame the node. Its pods can still
  be down because of the time before. The report names them under what was not checked.
- Budgets and failing pods are read in at most 20 namespaces of a node, and at most 5000
  VolumeAttachments of the cluster. The report says so when there are more.
- A taint that somebody set for a pool of nodes is no fault. It is a note, with who sets it when
  that is known:

```
NOTE: node/node-a has the taint
  node-role.kubernetes.io/control-plane:NoSchedule, so only pods with a
  toleration for it run there. It is set by the installer of the cluster, to
  keep workloads off the control plane.
```

- When a node lost a device from its capacity too, the API does not say what was there before. Only
  the pods that still ask for it show the difference. Without such a pod this is not detected. The
  report states the fact and gives no reason, because the API has none.
- A lease that looks old on a ready node is no cause. The clock of your machine can be wrong.
- The log of the kubelet and the host are not in the API of Kubernetes. The report says so, and the
  next step is `journalctl -u kubelet` on the machine. KubeTective never asks for `nodes/proxy`,
  because that right allows far more than reading.
- If a pod is broken because of its node, the next step of its report names this command.

It needs to read nodes, pods in all namespaces, leases, VolumeAttachments and CSINodes. An account
for one namespace cannot read a node, and the report says that.

### Disk full

A program that finds no space ends, and the pod is in a crash loop. The report names the disk and
not the crash loop. The path in the log line is compared with the mounts of the container:

```
$ kubetective investigate deployment/store -n prod
deployment/prod/store: CRASHLOOPBACKOFF, high, 87%

CAUSE: The volume of PersistentVolumeClaim store-data (10Gi) is full
WHO ACTS: unclear. The claim can be too small, or the application can keep more
  than it should.
FACTS:
  + log: "Error: ENOSPC: no space left on device, write '/data/db/0001.log'"
  + the container ends with exit code 1
  + /data is the PersistentVolumeClaim store-data (10Gi)
  + its StorageClass fast allows a claim to grow
NEXT: delete what is not needed in PersistentVolumeClaim store-data, or raise
  its spec.resources.requests.storage. StorageClass fast allows that
CHECK: kubectl rollout status deployment/store -n prod
```

| What the log says | What the report names |
|---|---|
| A path on a claim | The PersistentVolumeClaim with its size |
| A path on an emptyDir in memory | That volume, with its `sizeLimit` |
| A path on another emptyDir, on a hostPath or on no volume | The disk of the node |
| `disk quota exceeded` | A quota, not a full disk |
| The error of a PostgreSQL or MySQL server, in the log of the server | The only claim that the container mounts |
| The same error in the log of another program | The database server that it uses, not this pod |
| `could not resize shared memory segment` | `/dev/shm`, which has 64 MiB by default |
| `mvcc: database space exceeded` | The size limit of etcd. A larger disk does not help |
| `ENOSPC` for a file watch | The inotify limit of the node. No disk is full |
| No path, or paths on two volumes | That the volume is not known |

- The advice to enlarge a claim comes only when `allowVolumeExpansion` of its storage class allows
  it. If the class does not allow it, the report says so.
- The kubelet can be the one without space, while it pulls an image or makes the sandbox of a pod.
  Then the report names the disk of the node, and not the registry or the network.
- `who acts` is the workload owner only when the pod sets the size itself: an emptyDir in memory with
  a `sizeLimit`, or no volume at `/dev/shm`. For a claim or the disk of a node it is unclear.
- If a later error in the log names another reason, such as a setting or a connection, the disk is
  not the cause any more. The report shows the crash loop then, and `--details` has both. An error
  that only follows, such as "failed to save state", does not change the answer. A later line without
  a word like "error" or "failed" is not noticed.
- With `--prometheus-url` the report also says how full the claim was. It asks for
  `kubelet_volume_stats_used_bytes`, `kubelet_volume_stats_inodes_used` and their limits, only for
  the claims that the log is about. A volume without inodes has too many files. If less than
  90% of the space and of the inodes was used, the volume is not named as the cause, and
  `--details` shows the measured values. If the inodes are not known, it stays the cause with a lower
  score.
- Without the log there is no such cause. With logs from Loki only, the volume is not named.
- Other limits of the kernel, such as semaphores and eBPF maps, give the same error. They are not
  reported as a full disk.

### Paused on purpose

Some workloads do not run because a controller holds them back. Then the report names the
controller, and it does not advise to start the workload by hand.

**Jobs in a queue.** A suspended Job with the label `kueue.x-k8s.io/queue-name` waits for
[Kueue](https://kueue.sigs.k8s.io). The report names the queue. The reason comes from the
Workload that Kueue made for the Job:

```
CAUSE: job/prod/train waits in the Kueue queue team-a: couldn't assign flavors
  to pod set main: insufficient unused quota for cpu in flavor default-flavor, 4
  more needed
WHO ACTS: cluster setup. The Job waits in a Kueue queue, and the queue has no
  free quota.
NEXT: wait for the queue team-a, or look at its quota and at what is ahead
  (kubectl get workloads.kueue.x-k8s.io -n prod). Do not change spec.suspend of
  job/train
```

Sometimes waiting never helps. The queue does not exist, another setting is wrong, or the Job
asks for more than the whole queue can give. The report says so and what to change:

```
CAUSE: job/prod/train waits in the Kueue queue team-a, and waiting does not
  help: LocalQueue team-a doesn't exist
WHO ACTS: unclear. The Job names a Kueue queue that does not exist. The name can
  be wrong, or nobody created the queue.
NEXT: create the queue that the cause names, or name one that exists in the
  label kueue.x-k8s.io/queue-name of job/train. Do not change spec.suspend of
  job/train
```

`kubetective scan` finds these Jobs too. It does not list Jobs that wait their turn, or that a
person suspended.

It also tells apart a Job that Kueue stopped, one that waits for an admission check, and one
that Kueue deactivated. A suspended Job with another controller in `spec.managedBy` is
reported with the name of that controller. The same goes for a Job that another object owns,
such as the child Job of a JobSet:

```
ROOT CAUSE
  job/prod/train is suspended, and its controller JobSet nightly decides when it runs
```

[Who acts](#who-acts) is unclear then, because the report does not know why the controller waits.

A CronJob owns its Jobs too, but it never resumes one. A suspended Job without any of these
gets the advice to resume it, if it is meant to run.

**Workloads at 0 replicas.** These marks say that a tool did it on purpose:

| Tool | Mark |
|---|---|
| [dependency-watchdog](https://github.com/gardener/dependency-watchdog/blob/master/docs/concepts/prober.md) of Gardener | annotation `dependency-watchdog.gardener.cloud/meltdown-protection-active` on the workload |
| [kube-downscaler](https://github.com/caas-team/py-kube-downscaler) | annotation `downscaler/original-replicas` on the workload |
| [KEDA](https://keda.sh/docs/latest/concepts/scaling-deployments/#pausing-autoscaling) | annotation `autoscaling.keda.sh/paused-replicas: "0"` on the ScaledObject |

```
CAUSE: Service prices has no pods, because deployment/prices is scaled to 0.
  dependency-watchdog did that on purpose. It scales it up again when the nodes
  renew their leases at the API server
WHO ACTS: platform. dependency-watchdog scaled it down, because nodes do not
  renew their leases at the API server.
```

KEDA also scales to 0 when there is no work. KubeTective sees that when the ScaledObject may
go to 0 (`minReplicaCount` or `idleReplicaCount`) and its condition `Active` is `False`. Then
the advice is to check the trigger:

```
ROOT CAUSE
  Service prices has no pods, because deployment/prices is scaled to 0. KEDA did that, because none of its triggers is active. It scales it up again when one is active

RECOMMENDATION
  check the trigger of its ScaledObject, if there should be work (kubectl describe scaledobjects.keda.sh -n prod). Do not scale deployment/prices up by hand [LOW] - KEDA owns the number of replicas - it goes back to 0 while no trigger is active
```

In all other cases the report says that the workload is scaled to 0, and nothing about the
reason.

When you investigate such a workload itself, 0 replicas are a note and not a fault. The
severity is `INFO`, and a scan does not list it:

```
NOTE: deployment/prod/prices has 0 replicas, so it runs no pods. KEDA did that,
  because none of its triggers is active. It scales it up again when one is
  active.
```

Without a mark, the note ends with `No mark shows who set that`. A workload that a tool of the
table above scaled down on purpose is still reported with that tool as the cause.

The [cluster role](../deploy/rbac.yaml) lets KubeTective list the Workloads of Kueue and the
ScaledObjects of KEDA. Without that right the verdict still names the queue, and the report
says what it could not read, here with `--details`:

```
EVIDENCE GAPS
  ! no permission to read workloads.kueue.x-k8s.io. Not checked: what the Job waits for in the queue. Its label only names the queue [permission]
```

## Who acts

Every cause gets one answer to the question who has to do something:

| Answer | JSON | Who that is |
|---|---|---|
| workload owner | `workload` | The owner of the application: code, image, configuration, probes, requests |
| cluster setup | `cluster-setup` | Whoever set rules in the cluster: quota, admission policy, network policy, disruption budget, rights |
| platform | `platform` | Whoever runs the cluster: nodes, network plugin, storage, load balancer, DNS |
| unclear | `unclear` | The facts do not settle it |

If another service is down, the answer names it: `owner of service/prod/db`.

The answer comes from the facts and not only from the kind of cause. Some examples:

| Cause | Answer |
|---|---|
| The registry does not have the image | workload owner |
| The registry does not answer | unclear |
| The registry refuses the pull (401 or 403), and the pod has a pull secret | workload owner |
| The registry refuses the pull, and the pod has no pull secret | unclear |
| A commit came first, and its diff changed the setting that failed | workload owner |
| A commit came first, and the failure itself points at the workload, such as its memory limit | workload owner |
| A deploy came first, and nothing says what in it breaks the pods | unclear |
| A commit came first, and time is the only link | unclear |
| Argo CD or Flux deployed the broken version, and a pod of another version works | workload owner |
| A controller holds a Job back, or KEDA has no work | unclear |
| A Job waits for a Kueue queue that has no free quota | cluster setup |
| A Job asks for more than its whole Kueue queue can give | workload owner |
| A Job names a Kueue queue that does not exist | unclear |
| A Kueue queue points to a ClusterQueue that does not exist | cluster setup |
| The pod asks for more than the largest node has | workload owner |
| The pod asks for more than the largest node has, and an autoscaler is at work | unclear |
| Nodes have room, but they are full or tainted | unclear, or platform when a node is cordoned |
| A container passed its memory limit | workload owner |
| A container passed its memory limit, and the limit comes from a LimitRange or a webhook | [cluster setup](#values-that-the-workload-did-not-set) |
| The program cannot read its config file from a ConfigMap, and the log says so | workload owner |
| The program writes to its root file system, and the workload made that read-only | workload owner |
| A pod was evicted because its node ran out of memory | unclear |
| A crash whose log names a panic, a missing setting, a syntax error or a missing module | workload owner |
| A crash whose log names a connection, a full disk or another thing outside of the process | unclear |
| A crash whose log says nothing that the tool knows, or no error | unclear |
| A container ends with 137, and nothing in Kubernetes did that: no OOM kill, no memory limit, no failed probe | unclear |
| The same, and its node ran out of memory, was short of memory or restarted at that moment | platform |
| Another service refuses the password | unclear |
| An autoscaler names a target that does not exist | workload owner |
| An autoscaler names a kind that an add-on brings, and the cluster does not have it | unclear |
| No scheduler looked at the pod, and it asks for `default-scheduler` | platform |
| No scheduler looked at the pod, and it asks for another one | unclear |
| A Service sends traffic to a port that nobody listens on | workload owner |
| Nothing listens at the port of the probe, or the answer is 404 | workload owner |
| A probe times out, or the answer is a 5xx | unclear |
| The probe that kills the container times out, and the last rollout changed nothing but that probe | workload owner |
| A probe fails, and the log names a connection that does not work | unclear |
| The log cannot resolve a name, and the cluster DNS has no ready pods | platform |
| A pod with `hostNetwork` cannot resolve a Service, because its `dnsPolicy` is `ClusterFirst` | workload owner |
| The volume of the pod is on other nodes than the ones it asks for | unclear |
| The same, and the last rollout changed on which nodes the pod may run | workload owner |
| A claim waits for a provisioner that does not run | platform |
| A claim waits for a provisioner that runs or was not found | unclear |
| A run of a CronJob does not end, and the runs after it are skipped | unclear |
| A Job does not end because of its own sidecar | workload owner |
| A Job does not end because of a sidecar that a webhook added | cluster setup |
| The only nodes that fit do not report | platform |
| A disruption budget lets no pod go from a cordoned node | cluster setup |
| The same, and Kubernetes has not counted the pods of the budget for more than 2 minutes | platform |
| Two disruption budgets select the same pods | workload owner |
| A certificate is not issued or not renewed, because its ClusterIssuer does not work | cluster setup |
| The ClusterIssuer that issued a certificate before is gone | cluster setup |
| A certificate names an Issuer that is not in its namespace | workload owner |
| A certificate is not renewed, and nothing says why | unclear |
| Any failed probe on a node with a bad condition | unclear |
| An update asks for a chart version that does not exist | workload owner |
| The manifests of an update cannot be built, and the message names the fault in them | workload owner |
| The repo-server of Argo CD does not answer | platform |
| The tool that builds the manifests is slow, or its disk is full | unclear |
| A webhook refuses an object of an update, or it does not answer | cluster setup |
| An update waits for a workload that does not get healthy | unclear |
| A custom resource is not ready | unclear |

A wrong name is worse than none, because somebody forwards it. So the answer is `unclear`
when:

- the evidence is missing,
- a read was refused that could change the answer,
- two causes with different owners are close in score.

The answer `workload owner` needs a fact that names the workload. That nothing else was seen is no
such fact. So a log line that the tool does not know makes the answer unclear, and the reason
quotes the line.

If another service is down, its owner is the answer only when an investigation of that service
would say so too. A pod in `CrashLoopBackOff` alone does not say why. NEXT still names the service.

If several workloads on one node have the same symptom, a [scan](#what-a-scan-finds) gives none of
them to its owner. If they are in a [group](#what-broken-workloads-have-in-common), such as a node or
a zone, each of them has the answer of the group, and the group is the only place that says where to
look. Two of them are too few for a comparison. Then a note under the list names the node. Workloads
that restarted and are ready again count for that note too. A workload whose own facts name
another cause keeps its answer.

**Not visible** lists what the answer could not take into account. No collector reads the control
plane. The report says so only when the answer is platform or unclear and the control plane could
be behind the cause, for example for a node that does not answer or a missing load balancer. The
field `not_visible` in the JSON always has it.

The whole table, with a reason for each kind of cause, is in
[`internal/who/rules.go`](../internal/who/rules.go). Your [own rules](rules.md) can set the
answer with `who`.

### Values that the workload did not set

The cluster can change a pod after the workload made it. A LimitRange adds default limits, and a
webhook or the VPA adds or changes limits, images and sidecars. KubeTective compares the pod with
the template of its owner. When the cause rests on a value that only the pod has, the report says
where the value comes from:

```
CAUSE: Memory exhaustion: container terminated with OOMKilled 1 time(s) (memory
  limit 32Mi, set by LimitRange object-1 and not by the workload) - 5 restart(s)
WHO ACTS: cluster setup. deployment/workload-1 does not set the memory limit. It
  comes from LimitRange object-1.
NEXT: set an own memory limit in deployment/workload-1, or raise the default in
  limitrange/object-1
```

The name of the LimitRange needs the right to list `limitranges`. Without it the report says
LimitRange without a name. When neither a LimitRange nor the VPA left a mark, the report says that
something in the cluster set the value. If the template could not be read, nothing is said about it.

### The name of the owner

If the workload or its namespace has a label or an annotation named `owner`, `team` or
`contact`, the report shows it:

```
WHO ACTS: unclear. The image cannot be pulled, and the reason was not recorded.
OWNER: example.com/team payments, contact #payments-oncall (namespace/prod)
```

It also finds these names after a prefix, such as `example.com/team`. Set other names with
[`owner_keys`](configuration.md#settings-file). `app.kubernetes.io/managed-by` is not used,
because it names a tool. The text is cut to 80 characters. It can name a person, so
`sanitize` and `report` remove it.

A label named `contact` often holds an e-mail address, and other people can read a chat or a pull
request. So the text leaves your machine only when you set `owner_keys` or
`KUBETECTIVE_OWNER_KEYS` yourself. The default names are enough for that, if you write them down:

| Where | Default | After you set the keys |
|---|---|---|
| Terminal, `--format=json`, REST API, web console | shown | shown |
| Answers in Slack and PagerDuty | not shown | shown |
| `scan --slack` | not shown | shown |
| `--format=markdown`, such as the comment of the GitHub Action | not shown | shown |
| Answers of the MCP server, which go to a model provider | not shown | shown |
| Webhooks of `serve`, and the text that `--llm` sends to a model | never | never |

The choice is saved in the record of the incident. A record that was made without the keys stays
without the text, also when you set them later.

### Limits

- It is advice for the first message, not a decision about fault. The reason is always next
  to it. Read it before you forward it.
- A refused pull without a pull secret is often the login of the node, as with ECR, ACR and GAR.
  It can also be a wrong image name. The answer does not guess. KubeTective records the names of
  the pull secrets and never reads a Secret. A record from before v1.7.0 has no such names, so its
  answer is unclear.
- KubeTective does not know who owns what in your company. If your platform team also writes
  the network policies, read `cluster setup` as platform.

## How the score works

Each analyzer adds evidence terms with fixed weights. The score is their sum on
a [six-band scale](../internal/score/scale.go), and every term is printed. An
optional LLM can rewrite the explanation in plainer words. It cannot change the
score, the cause or the action.

Remediation is read-only by default. `kubetective action <incident-id>` shows
the change. It runs only with `--apply <action-id> --yes`. If Flux or Argo CD can undo the change, it
[says so](#flux-and-argo-cd). Inside of a cluster the account also needs
[deploy/rbac-actions.yaml](../deploy/rbac-actions.yaml).

A rollback goes to the newest revision that has ready pods now. During a failed rollout that is
mostly the version from before, because its pods still run. A revision whose pods fail, or that
has the same bad image, is never offered. Kubernetes does not keep whether a revision without
pods ever worked. If there is only such a revision, the risk is one level higher and the preview
says so:

```
    risk:    MEDIUM
    WARNING: revision 1 is not known to work. It has no ready pod on record, and Kubernetes does not keep whether it ever had one. Check its image and settings first
```

`--apply` asks the cluster for the change. It does not wait for the pods, so it names the command
that shows the result:

```
act-c13d7ccb: rollback of deployment/shop to revision 1 requested (template from replicaset shop-old1)
This does not say that it worked. Check it: kubectl rollout status deployment/shop -n prod
```

## Known limits

- The score is not a probability measured on real clusters. It adds up fixed
  weights.
- A Service that sends traffic to a port number no container declares is only
  listed as a hint, because declaring a port is optional. It is a cause when a second fact says the
  same: a probe of the pod passes on another port, or a caller logs a refused connection.
- When a password is refused, the report names the Secret and the key on both sides, as far as the
  specs name them. It never reads the Secret, so it cannot say which side is wrong. It names a service
  of the cluster only when the log names it, or when it is the only one the pod calls that is this kind
  of server, by its image or its name. When the log names another host, no service is named.
- What sends a SIGKILL from outside of a container is not in the API. The report names the node. It names a
  reason only when the node has one at that moment: an event `SystemOOM`, the condition `MemoryPressure`, or
  a restart. Events are kept for one hour in most clusters.
- A commit is linked by time and by what it changed. That is strong evidence, not proof.
  The report shows both, and you decide.
- If somebody changes a workload by hand while a sync runs, the sync is blamed.
- A Kustomization without `status.history`, from an older version of Flux, gives no time of a
  deploy. It is not blamed then. `--git-repo` can still find the commit.
- A pod that is older than the sync is not linked to it. So a changed ConfigMap that breaks a
  running pod is missed.
- An Argo CD Application for another cluster is ignored. If your cluster is registered in Argo CD
  under an outside address, the workload needs the tracking annotation or the label
  `argocd.argoproj.io/instance`.
- A NetworkPolicy is read, not tested. Some network plugins do not enforce policies.
- The expiry of a TLS certificate is known only when cert-manager manages it. Secrets are
  never read.
- A webhook is checked by its Service and its CA, not by a call. One that runs and answers with
  an error is found only after it refused something. A webhook with a certificate that is not trusted is
  such a case. The report then goes by the message of the API server.
- The event of a probe does not name its container. When two containers of a pod have a liveness probe and
  both fail, the quoted message can be that of the other one.
- When a log repeats the same line directly after each failed call, and the line only says that something
  failed, it counts as a result of the call. A line with a reason of its own does not.
- A last line that ends with a word such as "exiting" counts as a result of the failed call before it. So
  "license check failed, exiting" after a service that is only nice to have can blame that service.
- The DNS of a pod with `hostNetwork` is named only when the log or a probe command says which name failed,
  and a Service of that name exists.
- A volume on other nodes than the pod asks for is named only when the nodes and the volumes may be read.
  Both have no namespace, so a [role for one namespace](../deploy/rbac-namespace.yaml) cannot give that.
  The report then shows the message of the scheduler, and names what it could not read.
- Without Prometheus, CPU throttling is inferred from a very small CPU limit and
  probe timeouts. The score stays below 80% then.
- Dependencies are found by the name of a Service in the same namespace. A
  service named only in a Secret or in application code is not seen.
- A custom resource is linked to a pod by the name of a Secret or ConfigMap the pod misses,
  or by the name of a host the pod calls. The kubelet and the operator use other names
  sometimes, and then there is no link. The [cluster role](../deploy/rbac.yaml) does not
  include your custom resources. Add the groups you use.
- A scan knows a custom resource by its conditions, or by [a phase](#custom-resources) with a word
  such as `Failed`. A state in another field or with another word, such as `Lost`, is not seen.
- The sync windows of an Argo CD project are not read. An Application that automated sync should
  have changed and did not is a note, not a problem. So automated sync that stopped for another
  reason is only a note too. Argo CD does not say since when an Application differs from Git.
- A Job in a queue is recognised by the label of Kueue or by `spec.managedBy`. Other queue
  systems that suspend a Job without a mark look like a person did it.
- Causes that only the log names need the log. With `--no-logs`, `scan` and `investigate` say
  "crash loop" where they could say more, and they can name another cause. `scan --slack` reads
  the log and posts the cause without the quote.
- A GPU is known by what the node offers. Broken drivers show only as a GPU that is missing,
  or in the log of the application.
- `namespace/...` reports only the strongest problem in the namespace. The advice names its
  workload, for example "for deployment/prod/web: fix the probe". Use
  `kubetective scan -n <namespace>` to see all of them.
- The connection that a log names is read, not tested. An address outside of the cluster cannot be
  checked from the API.
- A provisioner is found by the arguments and the name of its Deployment. One that runs as a
  DaemonSet or outside of the cluster is not found, and then the report only names it.
- A mounted ConfigMap is linked to a log line by the path of the file. A program that does not log
  the path gives no link. The line with the path has to be the error, or the next line has to give a
  place in the file, such as "line 4".
- A StatefulSet or DaemonSet that is ready and loses a pod less often than every 10 minutes can be
  missed. So can every workload whose failed pods are deleted soon. See
  [pods that failed earlier](#pods-that-failed-earlier).
- A workload whose pods are preempted again and again, and that is ready in between, is not reported.
- A CronJob that fails now and then is quiet as soon as a later run works, also when every second run
  fails.
- A StatefulSet or DaemonSet that lacks some of its pods, because the API server refuses to create them, is
  not found by `scan` while its other pods are ready. `investigate` reads its events.
- A custom resource that is paused, suspended or finished is quiet for as long as it says so. A reason
  such as `AccountSuspended` is read as a pause.
- A CronJob with `Forbid` is reported from the second skipped run on, and only when the run takes
  longer than each finished run that is still there. A run that is younger than three minutes is
  never called stuck.

## Benchmark

The scenario suite runs on every commit:

```
138/138 scenarios passed
mutation gate: 111/111 causal claims held (the verdict changes when its evidence is removed)
noise gate:    138/138 verdicts held under 500 irrelevant observations
calibration:   130 ground-truth points (0 incorrect), accuracy 100%
```

75 scenarios were recorded on a real cluster, with faults put there on purpose. The
analyzers were written with the scenarios in view, so the 100% says that known bugs are
fixed. It is not a measure of new incidents. For that there are six tests, where the
engine saw the incidents for the first time:

| Version | New incidents | Right | Partly | Wrong |
|---|---|---|---|---|
| 1.3 | 23, mixed | 18 | | 5 |
| 1.5.2 | 31, in areas it was weak in | 8 | 16 | 7 |
| 1.6 | 21, in the same areas | 15 | 4 | 2 |
| 1.7 | 24, mostly in what is new in 1.7 | 13 | 4 | 7 |
| 1.7, second test | 14, six of them in areas that failed before | 6 | 3 | 5 |
| 1.8, workloads | 12, three of them healthy | 7 | 2 | 3 |
| 1.8, what is new | 6, about nodes, upgrades, changes and shared causes | 5 | 1 | 0 |

In the last five, the [answers](../hack/live/blind/answers.md) were written down
[before the run](../hack/live/blind/second/answers.md), also for
[1.7](../hack/live/blind/third/results.md), its
[second test](../hack/live/blind/fourth/results.md) and
[1.8](../hack/live/blind/fifth/results.md), and "partly" means that the reader has to
find the last step alone. The misses of the tests before 1.8 were worked on, so the same incidents say nothing new.
The author of the 1.8 test had read parts of this guide, so its second line is less blind than the first.
The same person wrote the incidents and the rules. Your cluster will have others. If it gets
one wrong, `kubetective report` helps you to send it. The
[scenario notes](../scenarios/README.md) list every case and its limits.

A suite without a miss cannot show how sure the engine should be, so `--adopt` refuses to
fit a new calibration to it. New incidents that it gets wrong would change that.

`kubetective benchmark --adopt` writes the fitted calibration to
`~/.kubetective/config.json`. After that, displayed confidence values change
(a 97% can become 85%). Without `--adopt` the
config is not touched.

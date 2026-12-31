# Changelog

All notable changes to KubeTective are documented here. The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project
does **not** yet follow Semantic Versioning (0.x - API may change).

## [Unreleased]

## [1.8.1] - 2026-12-31

The [blind test of v1.8.0](hack/live/blind/fifth/results.md) found six answers that were wrong or half
right. This version works on them. No new rights are needed.

### Added

- `investigate hpa/NAME` explains an autoscaler.
- Workloads that miss the same ConfigMap, Secret or key are one group in a scan and in the answer to many
  alerts. So are evictions by the limit of one LimitRange.
- A second fault beside a missing object is shown, in the JSON as `other_fault`.

### Fixed

- A scan names an autoscaler whose target does not exist. Before, it said "unknown" about a Deployment
  that is not there.
- A refused pod is explained by the newest message of the webhook. When its certificate is not trusted,
  the answer names the caBundle and the webhook configuration, not the Service.
- The report quotes the probe that killed the container, and gives the seconds of a timeout. Before, it
  could quote the readiness probe.
- `hostNetwork` with the dnsPolicy `ClusterFirst` is named when the name of a Service cannot be resolved.
- A volume that lives on other nodes than the pod asks for is named, with both sides.

## [1.8.0] - 2026-12-31

### Action needed

- **Apply `deploy/rbac.yaml` again.** The read role has new rights. Without them a report names what it could
  not read. They are:
  - `get` on `leases` in `coordination.k8s.io`, `list` on `volumeattachments` and `get` on `csinodes`, for
    `investigate node/NAME`
  - `get` on `storageclasses`, to say whether a full claim can grow, and whether a new one waits for the scheduler
  - `list` on `persistentvolumes`, for `upgrade-check`
  - `list` on `resourcequotas`, for `changes`. This one is in `deploy/rbac-namespace.yaml` too
- `upgrade-check` can also read which old API versions are still used. That needs `get` on the path `/metrics`.
  The rule is a comment in `deploy/rbac.yaml`, so it is off until you want it.
- **Alerts:** a notification of Alertmanager or Grafana gets one answer for all of its alerts. If a script reads
  the JSON of `kubetective alert`, look at the new field `alert_group`. The rest is still about the first target.
- `serve` logs its warnings to stderr without a setting.

### Added

- **Nodes:** `kubetective investigate node/worker-1` says why a node is not ready or takes no pods. Examples are a
  silent kubelet, a cordon, a taint, a GPU that is gone, no room, and a volume that does not detach.
- **Before an upgrade:** `kubetective upgrade-check` lists what stops a drain and what gets lost. It looks at
  budgets, webhooks, volumes, single pods and the room on other nodes. It drains nothing. `--exit-code` is for pipelines.
- **What changed:** `kubetective changes` lists new versions, rollbacks, syncs, scaling, nodes, webhooks and policies
  in a time window. It says what it cannot see. It blames nothing.
- **What they have in common:** when many workloads are broken, `scan` names what they share. That can be a node, a
  zone, a node pool, a storage class, a service, a registry, a provisioner of volumes or a deploy. It gives the
  numbers of the healthy pods too.
- **Many alerts, one answer:** the answer names the common cause, the alerts that it explains, and the ones that it
  does not explain. For 15 minutes after that, an alert with the same cause gets a short answer.
- **The disk that is full:** the report says which one it is. It can be a claim, a volume in memory, the disk of the
  node, a quota, or no disk at all. It says whether the claim can grow.
- Alerts about a node lead to the node, also those of the node exporter.
- **Two budgets for one pod:** `scan` and `investigate` say that they stop the drain of a cordoned node, and name
  them. Kubernetes evicts no such pod, even when both budgets have room.
- The console has pages for the upgrade check and for the changes. The API has `/v1/upgrade-check` and
  `/v1/changes`. MCP has the tools `upgrade_check` and `changes`.
- **One cause for pods that no scheduler looked at:** `scan` and an answer to many alerts name the scheduler once,
  and not each pod.
- A process that SIGKILL ended has a reason when its node has one: it ran out of memory, was short of memory, or
  restarted at that moment.
- A scan names a node that ended pods and is still not ready or under pressure, also when the workloads run
  elsewhere by now.
- A pod that filled its node, or that crossed its own limit, keeps its own cause on a node under pressure. A pod
  that was only evicted goes with the node.
- When a dead node is the cause, a note says that the workload also keeps failing by its own limit.

### Changed

- The next step for a workload on a bad node is `kubetective investigate node/NAME`, and no longer
  `kubectl describe node`.
- When many workloads share a problem, each of them has the answer and the next step of the group.
- An eviction because of a storage limit names the LimitRange that set the limit.
- Pods that a LimitRange refuses have its numbers in the cause and in the next step, also in a scan.

### Fixed

- `serve` looked only at the first alert of a notification. Now it looks at every target, at most ten for one answer.
- A second alert on the same target was ignored for ten minutes. Now it is looked at when it is another alert, when
  its severity went up, or when it was resolved in between.
- An alert about a machine led to the pod of the exporter that reported it.
- A workload that is ready elsewhere got the status `NODEPRESSURE` or `EVICTED` when its old pod had ended with exit
  code 0 at the eviction.
- A workload whose pods are evicted again and again was healthy in `scan` when its program ends with exit code 0
  at each eviction.
- The status could be `NODEPRESSURE` while the cause was a limit of the pod. Now both are about the same problem.
- **Blocked drains that nobody saw:** a scan was silent when it could not read the pods behind a disruption
  budget. Now it names them as not checked. It also finds a blocked drain in a namespace with more than 1000 pods,
  and `investigate` finds one in a cluster with more than 2000 nodes.
- A disruption budget that was just made or changed was reported as blocking a drain, before Kubernetes had
  counted its pods. For 2 minutes it is now too early to say.
- The next step for a blocked drain was one more pod for every budget. That does not help when the budget lets no
  pod go, cannot count its pods, or is not counted at all. Now each of these has its own step.
- After about ten similar events Kubernetes puts words before their message. Rules that read how a message begins
  missed those.
- A workload that runs again elsewhere was still blamed on the node that had ended its old pod. Now `investigate`
  finds no fault, and a note names the old pods and the node.
- In the first minute after a node died, a scan said that its pods "began to start" and that it was too early to
  say. Now they are a problem at once.
- "Two causes are close" could name the same thing twice, for two drains of one node. Now it names the budgets.
- `investigate` took 20 seconds and more for a workload with 80 failed pods, such as evicted ones. It asked the API
  server about each pod again. Now it reads what the pods share once, and only the newest 3 failed pods and the
  oldest one in full.
- Alerts that waited when `serve` stopped were lost without a word. Now it answers them first, for up to 25 seconds,
  and logs the rest. The log also says when it is not known whether an answer was posted.
- A workload that was scaled to 0 or deleted, or a Job that was suspended, was still reported because of its old
  failed pods. For a workload at 0, the report even said that the next pod can fail. Now `scan` is quiet about it, and
  `investigate` says that it is scaled to 0 or suspended.
- Ages under one minute read "0 minutes". Now they read "less than a minute".

## [1.7.1] - 2026-12-30

### Fixed

- **v1.7.0 hid workloads whose pods are evicted again and again.** When each pod crosses its own storage
  limit and the next one is ready at once, `investigate` said that nothing is wrong and `scan` did not
  list the workload. v1.6.1 reported it. Both report it again, with the cause, how many pods failed in the
  last 30 minutes, and that the workload is ready for now. It counts from 3 pods on that failed one
  after the other, while the last one failed in the last 10 minutes. One or two evictions stay quiet, and so
  do many replicas that a node evicts at once.
- **Pods that their node evicts again and again count too**, such as one that eats the memory of the node. The
  cause quotes the kubelet. Who acts is the workload owner only when the kubelet's numbers show that a container
  took much more than it asked for. When a node evicted pods of 3 workloads or more, a note names the node.
- **One failed pod every 16 minutes was silent all day.** A workload that loses a pod now and then, for 3 hours
  or more, is a WARNING.
- **StatefulSets and DaemonSets that lose one pod after the other were called healthy.** Their controllers delete
  the failed pods, so `scan` and `investigate` now read the events about them. What events cannot tell is in the
  [guide](docs/guide.md#pods-that-failed-earlier).
- **A Job with many tries was too early to say for hours.** It is a problem from 3 failed pods without a success
  on, or 10 minutes after the first failure. `began to fail` is the time of the oldest failure.
- An indexed Job with an index that has no tries left is a problem until the Job ends, not only for the window
  of the scan.
- **Custom resources with a reason such as `Incomplete`, `NotCompleted` or `SuspendFailed` were never reported**,
  and `ProvisioningFailed`, `InstallingFailed`, `CreatingFailed` and `UpdatingFailed` waited for an hour. They
  count like every other fault. A Percona object that stays in `initializing` for more than an hour after an error
  is a problem too.
- `investigate` with the status `STARTING` names the reads that were refused, such as events.
- **A word in one line of a log was tied to something that the line does not name:**
  - "It cannot read its config file" needs an error about that file. An invalid license key is none.
  - A refused password names a service only when the log names it, or when the kind of server fits. An outside
    database is not taken for a service in the cluster.
  - The next step no longer names a password setting that belongs to another server.
  - The advice to change an image needs a version of a client or server in the last error.

## [1.7.0] - 2026-12-30

### Action needed

- **Apply `deploy/rbac.yaml` again.** The read role has new rights. Without them a report names what it could
  not read. They are:
  - `list` on `limitranges`
  - `list` on `validatingwebhookconfigurations` and `mutatingwebhookconfigurations`
  - `list` on `certificaterequests`, and `get` on `issuers` and `clusterissuers` of cert-manager
  - `get` and `list` on the sources of Flux: `gitrepositories`, `ocirepositories`, `helmrepositories`,
    `helmcharts` and `buckets`
- **The write role has its own file.** `deploy/rbac.yaml` only reads now. The role `kubetective-actions` for
  `action --apply` is in `deploy/rbac-actions.yaml`.
  - `kubectl apply` keeps the old role. If you do not want it, delete it:
    `kubectl -n prod delete rolebinding,role kubetective-actions`.
  - Argo CD and Flux with prune delete it. If you use the actions, add the new file first.
- **MCP:** `investigate` returns a short answer by default. Ask for the whole result with `"detail": "full"`.
- **The text report is short.** `--details` prints everything, as before. `--format=json` still has the whole
  result. If a script reads the text, add `--details` or use JSON.
- **More kinds of items in a scan:** the JSON of `scan` and `/v1/scan` can list updates and custom resources
  next to workloads. The new field `type` tells them apart.
- The first scan with a `--state` file of v1.6 counts old failed updates, custom resources and risks as known.
  It posts one line with their number.

### Added

- **Who acts:** each cause says who has to do something. The answer is the workload owner, the cluster setup,
  the platform or unclear, with a reason. It is in reports, scans, alerts, the console, the API and MCP. Your
  own rules can set it with `who`.
- The name of an owner from labels and annotations. Chats, pull requests and MCP show it only when you set
  `owner_keys`.
- **A command to check the fix** in each report, when there is something to ask for. It only reads.
- **Failed updates:** `scan` lists objects of Flux and Argo CD that did not go in, also while the old pods still
  run. `investigate` takes `kustomization`, `helmrelease`, `application` and the Flux sources.
- **Custom resources:** `scan` lists those that their operator calls not ready. The settings under `scan`
  change what counts. `deploy/rbac-custom-resources.yaml` is an example of the rights.
- **Risks:** `scan` lists webhooks that cannot answer and can stop new pods, and cert-manager certificates that
  are not renewed. They are apart from what is broken. `--slack` posts new ones.
- `investigate certificate/web` explains one certificate. An issuer that is gone or does not work is named.
- **Too early to say:** `scan` names what began to fail a moment ago, and does not call it broken yet.
- `deploy/rbac-namespace.yaml` gives the reads for one namespace, with a Role.
- **Values that the workload did not set:** the report names the LimitRange that set a limit, and says when a
  webhook changed an image or added a sidecar.
- New causes:
  - a run of a CronJob that does not end, and a Job that a sidecar keeps alive
  - a volume whose provisioner does not run
  - a connection that the log names, when a probe fails without a message
  - a cluster DNS without ready pods
  - a config file that the program cannot read, and a write to a read-only root file system
  - a pod that no scheduler looked at
  - a Service whose `targetPort` nobody listens on
  - a name that no Service has, with a similar name and the setting that holds it
  - a container that something outside of it kills, when it is no OOM kill and no failed probe
  - a pod that waits, because the nodes that fit do not report
- The next step names the field and value that the API server refuses.
- When a password is refused, the next step names the Secret and the key of both sides. When versions do not
  fit, it names the image and the workload or CronJob.

### Changed

- **The next step names the object** with its kind and name, and the thing to change when the facts name it. If Flux
  or Argo CD manages the workload, it says to change it in Git.
- **Restarts:** a container that restarted and is ready since then is no longer listed as broken. It has a line of
  its own. A crash loop that pauses gets a warning there.
- The restart of a node is one line, and not one for each of its pods. A node that is still not ready is a
  problem.
- Commands in the terminal have `--context` or `--kubeconfig` when you chose another one than the current.
- A scan of a big cluster asks for a list that fails only once. Requests have a time limit, and the scan names
  what is missing.
- `benchmark` fails when a scenario names the wrong side for who acts.
- A pod within its startup probe, or before its first readiness check, is starting and not broken. The report has
  the status `STARTING` and says how much time is left.
- A Job with tries left is too early to say.
- Long messages keep their end, where the reason stands.

### Fixed

- A deploy or a commit that is linked to a failure by time only no longer decides who has to act.
- A connection that failed once at the start and works now is not named as the cause.
- `scan` no longer says that nothing is broken while something is held back or crashed more than once.
- **Passwords and tokens:** more kinds are removed from logs and messages, such as passwords with a slash or an at
  sign, flags of commands, and messages that are cut.
- Control characters from the cluster do not reach the terminal in any command.
- `sanitize` keeps the kind of an object that a fact names, and replaces its name.
- A failed pod is no problem when its Job finished or its workload has all replicas ready.
- A scan reads fault conditions in any case, such as `error` of Percona, and those of RabbitMQ. An operator that
  reports an error is listed after 3 minutes, and not after 10.
- A pod without a node is no longer said to find no room when no scheduler said that. No sentence ends in an
  empty reason.
- The advice to add a startup probe does not appear when there is one.

## [1.6.1] - 2026-12-30

Apply `deploy/rbac.yaml` again after the upgrade. The role has two new read rights: `workloads` of Kueue
and `scaledobjects` of KEDA. If you use `deploy/scheduled-scan.yaml`, apply that again as well.

### Fixed

- **The wrong cluster:** `investigate`, `alert`, `serve`, `mcp` and `action` ignored `KUBETECTIVE_CONTEXT`
  and the `context:` setting when they connected, and used the current context of the kubeconfig. `scan` and
  `doctor` ignored `context:`. So `action --apply` could change another cluster than the one you had chosen. All
  commands now choose the cluster in one place, and a context that does not exist is an error.
- **Apps of other teams:** a Degraded Argo CD application or Flux object could be named as the cause although
  it had nothing to do with the workload. Now only the one that manages the workload counts.
- **Deploys blamed too early:** a workload that crashes makes its own app Degraded, and that looked like a
  cause. Now a deploy by Flux or Argo CD is a cause only when the broken pods run a version that was made
  during it. Otherwise the report names the deploy as a hint and does not advise a rollback.
- **The wrong commit:** Flux and Argo CD keep little history, and the report could name a commit that came
  later. Now it names the right one, or none.
- **Rollbacks that do not last:** when Flux or Argo CD manages the workload, the advice is to revert in Git.
  `action` warns that the tool can undo the rollback.
- A crash that was there before the last rollout is no longer blamed on it.
- `scan` reads the log of one pod per broken workload, so that it names the same cause as `investigate`.
  `--no-logs` turns that off. `scan --slack` leaves log lines out unless you add `--slack-logs`. The MCP
  tool `scan` and `POST /v1/scan` can quote one, as `investigate` does.
- The optional LLM no longer gets a log line that a cause quotes. The docs promised that.
- **Paused on purpose:** the advice for a Job that waits in a Kueue queue or belongs to another controller is
  no longer to resume it. The advice for a workload that KEDA or a downscaler set to 0 is no longer to scale
  it up.
- **Kueue:** a Job whose queue does not exist, or that asks for more than the queue can ever give, is no
  longer told to wait. `scan` finds such Jobs.
- **Healthy pods blamed for old events:** a pod that had waited for a node, a volume or an image and runs now
  is no longer reported as broken.
- **Rollbacks:** `action` offers the newest revision that has ready pods, and never one that is known to fail. When
  none has, it says so and the risk is higher. It covers bad images too. After `--apply` it gives a command to
  check the result instead of claiming success.
- **"Fixed by":** an action that was applied counts as a fix only after a later investigation finds the
  workload healthy. If the cause comes back, the report says that the action was tried.
- An application that never opens its port is no longer said to start slowly for certain.
- **Refused reads:** when the account may not read endpoints or pods, a healthy service or a network policy
  is no longer blamed. The report lists what could not be read.
- Flux objects in another namespace than the workload, such as `flux-system`, are found.
- Advice for a namespace names the workload that it is about.
- A Flux object without a status no longer stops the investigation.
- Names in alert labels are checked, and control characters are not printed.

### Added

- **Access to one namespace is enough:** without rights in the whole cluster, `scan` looks at the namespace
  of your context and says so. `scan -A` insists on all namespaces and fails without the rights.
- `doctor` checks what your account may read and what would be missing without it. `-n` picks the namespace.
- `scan` lists what it could not read and what it never checks.
- **Answers to alerts** name the alert, and never say that nothing is wrong while it still fires. They list
  what was not checked. A cause is given only when it fits the alert.
- Answers name the cluster. A context name is shown only when it is one plain word, because it can hold a user
  or an account number. Set `cluster_id` to choose the name yourself.
- `alerts.base_url` or `KUBETECTIVE_BASE_URL` adds a link to your web console to each answer.
- The queue that holds a Job, and the reason that Kueue gives.
- The report names the application, the revision and the minutes between the deploy and the failure.
- A change that Flux or Argo CD could not apply is listed, also when the workload is healthy.
- A target that does not exist gives names that are similar.
- A workload with 0 replicas gets a note that says so, and who did that when a mark shows it.

### Changed

- `action` names the cluster. `action --apply` refuses to run when the incident was recorded on another one.
- The current context now also selects its profile under `clusters:` in the settings.
- `sanitize` removes the messages of Kueue.

## [1.6.0] - 2026-12-30

### Added

- **Rollouts that do not move:** a paused Deployment, a partition, the strategy `OnDelete`, and a
  StatefulSet that stops at its first broken pod. A crash or a failing probe that came with the last
  rollout says what that rollout changed.
- **Drains:** the PodDisruptionBudget that keeps a pod on a cordoned node.
- **Pending pods with a plain reason:** GPUs that no node offers or that others use, requests larger
  than every node, labels, taints, cordoned nodes, host ports, scheduling gates and spreading rules.
- **Custom resources:** a pod that waits for something an operator should provide names that resource and
  what it says. If the operator is down, the report says so.
- **Causes named in the log:** denied permissions (RBAC), programs for another CPU, GPUs that are
  missing, and GPU memory that is full.
- Autoscalers that cannot read their metric, applications that start slower than a probe
  allows, calls to a port the service does not have, workloads scaled to 0, suspended Jobs, readiness gates,
  admission policies, and namespaces that hang because an extension API is down.
- `serve` can ask for a token (`KUBETECTIVE_SERVER_TOKEN` or `--auth-token`). The console has a login.
- `serve` has its API description under `/openapi.json`.
- `incidents rm` and `incidents prune` remove records. Both only print them until you add `--yes`.
- `incidents` has the filters `--status`, `--severity` and `--cluster`.
- `benchmark --filter` runs a part of the suite, and `--verbose` prints the evidence.
- Windows binaries for amd64 and arm64.
- 26 scenarios from a real cluster.

### Changed

- `serve` lets one address start 60 investigations and scans per minute. `--rate-limit 0` turns that off.
- `serve` warns when it has no login and other machines can reach it.
- The cluster role in `deploy/rbac.yaml` also reads ControllerRevisions, PodDisruptionBudgets,
  APIServices and CustomResourceDefinitions. Apply it again. Add the API groups of your operators
  yourself: the report says when it was not allowed to read one that may matter.
- `scan` also finds autoscalers, drains and namespaces that are stuck. It takes a bit longer.
- Records are written in one step, so nobody reads half a file.

## [1.5.2] - 2026-12-30

### Changed

- The MCP tools say what they return, when to use another tool instead and what they touch.
  They are marked read-only, and the server sends short instructions to the client.
- Building from source needs Go 1.27. The Kubernetes libraries are now 0.38.

### Fixed

- The MCP tool definitions said that `incident_id` can be a path. Only ids work.
- An incident file can only be written inside its own directory, whatever its id says.
- `list_incidents` returns an empty list instead of `null` when nothing is recorded.

## [1.5.1] - 2026-12-30

### Fixed

- `kubetective mcp` starts without a cluster. It stopped with an error before, so an AI app
  only saw a dead server. `investigate` and `scan` now say what is missing, and connect
  as soon as the kubeconfig is there.

## [1.5.0] - 2026-12-29

### Added

- `kubetective report <incident-id> --cause "..."` for a wrong answer. It writes a copy of
  the recording without names and prints a link to a filled-in GitHub issue. Nothing is sent.

### Changed

- A commit from more than 30 minutes before the failure is not blamed for its time alone.
  Its diff has to explain the failure, or a rollout has to lie in between.
- A process that ends by itself while its probe fails is a crash. The probe is the symptom.
- A probe that runs a command against another address and gets no answer is reported as an
  upstream problem, with a low score. Services in the same namespace were found before.
- `sanitize` keeps `http://localhost` in messages, without port and path.
- The benchmark counts a cause on the node as a competitor of the causes on its pods. All 65
  scenarios pass and gate the build. A suite without a miss cannot calibrate confidence, so
  `--adopt` refuses to.

## [1.4.0] - 2026-12-29

Reads what a commit changed, and follows traffic from outside into the cluster.

### Added

- `--git-repo` compares a commit with its parent. The report names the settings that
  changed. A change that explains the failure adds points, for example a lower memory
  limit before an OOM kill. A change that cannot explain it takes points away. A commit
  that changes nothing in the workload is not blamed. Manifests, Kustomize files and Helm
  values are read, Helm templates are not. Values other than limits, images, replicas,
  ports and probe timings are never shown.
- Targets `ingress/`, `httproute/` and `gateway/`. New causes: a route to a missing service
  or port, a missing ingress class or Gateway, a route that a controller refused, and a
  Gateway that no controller handles.
- cert-manager certificates that expired or were never issued.
- NetworkPolicies that block a call between two services, or DNS.
- Services named in the ConfigMaps of the workload count as dependencies. Values are not
  recorded.
- The console shows what a commit changed as readable lines.
- Your own rules in YAML: `--rules`, `KUBETECTIVE_RULES`, `rules:` in `kubetective.yaml`,
  and `kubetective rules check`. See [docs/rules.md](docs/rules.md).
- `kubetective scan` checks ingresses, HTTPRoutes, Gateways and certificates.
- 26 new scenarios, recorded on a real cluster with `hack/live/`. Version 1.3 ran on 23 of
  them before any rule for them was written, and got 18 right.

### Changed

- A commit loses points when a service the workload calls is down and the diff does not
  explain that.
- A container that the kubelet kills after failed liveness probes is reported as a probe
  problem, not as a crash of the application.
- `deploy/rbac.yaml` reads network policies, ingress classes, Gateway API routes and
  cert-manager certificates, and gets single ConfigMaps. Apply it again.

### Fixed

- An unbound PersistentVolumeClaim shows the reason from its events. It was always empty
  on a real cluster.
- Commit times in the timeline use the same time zone as the other lines.

## [1.3.0] - 2026-12-29

Failures without a crash loop. Version 1.2 called some of them healthy.

### Added

- Eight analyzers: pods refused by a quota, a policy or a webhook, nodes that are not
  ready, load balancers without an address, volumes that cannot be attached, network
  setup (CNI) errors, containers that cannot start, failed Jobs, and deletions that do
  not finish.
- Targets `job/` and `cronjob/`.
- The error line of a crash. The report quotes the first real error in the log of the
  run that ended, with secrets removed.
- What the last rollout of a Deployment changed, without Git: images, limits, probes
  and the names of env variables. Env values, commands and arguments are not shown.
- `kubetective scan` finds problems that have no pods: workloads that cannot create
  any, load balancers, failed Jobs and stuck namespaces. It names the kinds it was not
  allowed to list.
- `kubetective scan --state FILE` reports only new problems. `--slack` posts them to a
  channel. `deploy/scheduled-scan.yaml` runs both on a schedule.
- Alerts with the labels `job_name` and `cronjob` find their Job.
- Five guides and a comparison with k8sgpt on the docs site.

### Changed

- `deploy/rbac.yaml` allows reading Jobs and CronJobs. Apply it again. Without it, a
  scan says that it could not list them.
- A failed Job is listed in a scan as the Job, not as its pod.
- The comparison with other tools is corrected. It said that k8sgpt needs a language
  model for its findings, which is wrong.

### Fixed

- A Deployment whose pods are refused, a pod on a node that stopped answering, and a
  Service with a port name that no pod has were reported as healthy.

### Security

- The digest for the optional language model could contain unfiltered text from cluster
  messages, such as an address in an event, and quoted log lines. Text is now filtered
  and log lines are left out.

## [1.2.0] - 2026-12-29

A web console in which every score leads to the raw facts behind it, and a timeline
that starts at the first failure.

### Added

- A web console, served by `kubetective serve`. It shows the incident list, the
  timeline, ranked causes, a resource map, changes, and every fact. Each piece of
  evidence has a number that leads to the raw facts behind it. It replaces the
  old incident pages.
- `kubetective serve --demo` opens the console with sample incidents. No cluster
  needed.
- `evidence[].facts` in the JSON result: the ids of the observations behind each
  piece of evidence. `observation` was always empty and now holds the first one.
- REST: `GET /v1/incidents/{id}/report`, `GET /v1/incidents?view=summary`,
  `POST /v1/scan` and `GET /v1/server`.
- Commits are listed under WHAT CHANGED.

### Changed

- WHAT CHANGED no longer lists failures such as `Unhealthy` or `BackOff`. They are
  symptoms, not changes.

### Security

- The server refuses POST requests that another website starts in a browser.

### Fixed

- The timeline starts counting at the first failure. It used the pod's start, so a
  commit between the start and the crash was shown and ranked as if it came after the
  failure. Causes and scores did not use this time and stay the same.
- The GitOps evidence line names the state when the controller gives no message.
- `kubectl kubetective --help` shows the command as typed, for the Krew install.

## [1.1.0] - 2026-12-29

The verdicts that were wrong in 1.0 are fixed, and the engine says "unknown" when
it does not know. New: a demo, a cluster scan, markdown reports, exit codes, a
GitHub Action, and answers in the alert's thread.

### Added

- Five analyzers: missing Secret or ConfigMap (or a key in one), blocked init
  container, eviction, CPU throttling, and upstream dependency.
- Dependencies. The collector finds the Services a pod calls in its probes, init
  containers, env values and arguments. A frontend is no longer blamed for its
  backend, and the cause is followed two steps. Only the name of the Service is
  kept, never the value it was found in.
- `BLAST RADIUS` in the report: the workloads that call the broken one.
- Targets `service/`, `statefulset/` and `daemonset/`, and the short names
  `deploy`, `po`, `svc`, `sts`, `ds`, `ns`.
- `kubetective demo`: a real report without a cluster.
- `kubetective scan`: finds everything that is broken, investigates one pod per
  workload and ranks the results. Also an MCP tool.
- `--format=markdown` for `investigate`, `replay`, `alert`, `demo` and `scan`
  (#4). Secrets are scrubbed, and text from the cluster cannot add links or
  mentions.
- `--exit-code[=severity]` for `investigate`, `replay` and `alert` (#5): 2 when
  the verdict reaches the severity, 3 when there is no verdict.
- A GitHub Action that waits for a rollout and comments the cause on the pull
  request when it fails. See `docs/github-action.md`.
- Alertmanager payloads, PagerDuty v3 webhooks, `alert --reply`, and the endpoint
  `POST /v1/alerts/{provider}` in `serve`. The verdict is posted to the Slack
  thread of the alert or to the PagerDuty incident. The endpoint is off until a
  token is set.
- `SEEN BEFORE` in every report: earlier incidents with the same cause and what
  fixed them. `kubetective incidents resolve <id> <note>` writes down a fix.

### Changed

- "Configuration regression" needs a commit, or a GitOps controller that reports
  trouble. Before, it was the fallback for everything, at 65 to 79%.
- When something is broken and no analyzer matches, the status is `UNKNOWN` and
  the report lists what is broken. When the target cannot be read, the status is
  `NODATA`. Both used to look like a healthy result.
- Four of the five live recordings the engine got wrong now gate the build. The
  suite has 31 scenarios.
- The note about similar incidents on stderr is gone. `SEEN BEFORE` replaces it.
- `deploy/rbac.yaml` no longer asks for access to Secrets. It was never used.

### Fixed

- An OOM kill was missed once the container had restarted. The kubelet keeps it
  only in the last state, which was not recorded as a termination.
- A commit made after the crash was still blamed for it.
- Init containers were always recorded as waiting, because their state was read
  from the wrong list.
- A pod that already has a node is not reported as unschedulable.
- A Service whose pods are not ready is not reported as a selector mismatch.
- `serve` and `mcp` kept the list of Services from the first request for their
  whole life, and parallel requests could race on it.
- REST and MCP read `kind/namespace/name`, the form that records use, in the
  wrong order.
- Resolved Grafana alerts no longer start an investigation.
- Deprecation warnings of the Kubernetes API are not printed into the report.

## [1.0.3] - 2026-12-11

No engine changes. This release makes KubeTective easier to find and to use
from AI agents, and tightens the release flow.

### Added

- MCP Registry entry (`server.json`, name `io.github.GlediLami/kubetective`).
  The container image carries the `io.modelcontextprotocol.server.name` label
  the registry checks.
- Agent skill `skills/kubernetes-incident-investigation`: when a coding agent
  should use KubeTective and how to report its findings.
- `llms.txt` and a generated `llms-full.txt` on the docs site, plus canonical
  URL, Open Graph and JSON-LD metadata and a sitemap.
- `RELEASING.md`, the full release runbook.

### Changed

- The docs site is rewritten for users.
- `hack/release.sh` stops when not on main, on a dirty tree or without a
  changelog section. `server.json` and the site's version numbers are checked
  by `hack/check-version.sh`.
- deb/rpm packages list a real maintainer address and the docs site as
  homepage.

## [1.0.2] - 2026-10-16

Fixes from a live check on a kind cluster (Kubernetes v1.36).

### Security

- The REST endpoint `GET /v1/incidents/{id}`, the web UI and the MCP tools
  (`read_incident`, `replay`, `action_preview`) accepted a file path as the
  incident id, so any readable `.jsonl` file on the host could be returned.
  Ids from the network are now plain record names in the store
  (`record.Store.LoadID`). The CLI still accepts paths.

### Fixed

- DNS analyzer: a healthy coreDNS with no DNS-related event no longer creates
  a hypothesis. It used to make "DNS resolution failure (0 DNS errors)" the
  top cause for healthy workloads.
- Crash loop analyzer: a non-zero exit after at least two restarts is a crash
  loop even between back-offs, so the verdict no longer depends on when the
  investigation runs. The exit code is also read from the container's last
  termination state.
- `namespace/<name>` targets listed pods in the empty namespace and found
  almost nothing. They now collect the named namespace.
- Targets without a namespace (Slack and PagerDuty alerts, bare CLI targets)
  use the settings namespace, then the kubeconfig context namespace, then
  `default`. Alert text also understands `deployment/ns/name`,
  `namespace=ns`, `-n ns` and `in namespace ns`.
- The incident store follows `KUBETECTIVE_HOME`, so `doctor` checks the
  directory records are written to.
- `evaluate` printed the expected category under "top category". It now shows
  both columns.
- The printed dry-run command of an action includes `-n <namespace>`.

### Changed

- `benchmark` and `evaluate` no longer write the calibrated temperature to
  `config.json` on every run. Pass `--adopt` to persist it.
- README rewritten in plain language, with a "Known limits" section.

## [1.0.1] - 2026-08-16

Post-1.0 hardening. The theme is honesty about what the engine can and cannot
support: a confidence number it refuses to fit without evidence, a benchmark
that reports its own misses, and a release anyone can verify without trusting
us.

### Added

- **Mutation gate** — scenarios now declare what their verdict *depends on*
  (`mutations:` in `scenario.yaml`). The gate deletes that evidence, replays,
  and requires the verdict to move as declared. A pass-only suite cannot
  distinguish an engine that reasons from one that keys on which analyzer
  fired; 13 causal claims now check the difference.
- **Noise gate** — every scenario is additionally replayed buried under 500
  irrelevant observations from unrelated workloads, spread across the same
  window. Recorded scenarios carry 4-25 observations; a production namespace
  carries thousands, and nothing previously probed that gap.
- **Hard set** — three genuinely under-determined scenarios
  (`ambiguous-oom-or-node`, `ambiguous-stale-commit`,
  `ambiguous-probe-or-crash`) marked `advisory: true`: they report and feed
  calibration but never break CI. New ground-truth fields `max_score` and
  `expect_competing` assert hedging rather than correctness.
- **`kubetective sanitize`** — redacts a recorded incident for sharing.
  Identifiers become sequential pseudonyms that preserve their relationships
  (a deployment stays recognisably the parent of its pods, so change
  attribution still works); free text is scrubbed for emails, IPs, URLs,
  tokens, and keys; well-known Kubernetes names pass through. Verdict-
  preserving, with a gate asserting every scenario replays to an identical
  category and confidence after redaction.
- Contradicting evidence extended from 2 analyzers to 7 (`probe`, `dns`,
  `scheduling`, `service`, `configregression` join `oom` and `crashloop`),
  each with a test proving the contradiction fires and lowers the score.
- `internal/score/scale.go` documents the six-band weight scale; all 30-odd
  analyzer weights now reference a named band instead of a bare float.
- `StatusLabel()` / `Precedence()` on the `Analyzer` interface: the incident
  status card is derived from the registry, so adding an analyzer no longer
  means editing a rank map and a switch statement in the engine.
- **`kubetective scenario new`** — drafts a benchmark scenario from a recorded
  incident (closes #13). Sanitises the record, replays it to capture the
  observed verdict, then removes each observation kind in turn to find which
  evidence the verdict rests on; load-bearing kinds become proposed mutations.
  Round-tripping `dns-failure` through it reproduces both mutations that
  scenario declares by hand, which is the test that guards the sweep.

  The draft is marked unfinished by construction. It carries the engine's own
  answer, and a contributor who commits that unedited has added a scenario that
  can only ever confirm the engine's current opinion — so the file leads with
  that warning, every ground-truth field is a TODO, and the command prints what
  to check. Sanitisation is the default; opting out is loud.
- `benchmark.Sweep` — the evidence sweep as a reusable primitive, asking the
  mutation gate's question exhaustively rather than against declared claims.
- **OpenAPI 3.1 spec** at `docs/openapi.yaml` — 7 paths, 24 schemas, every
  response type of the REST server described. Renders in Swagger UI or Redoc.

### Changed

- **README cut from 530 lines to 186.** It was a manual, not an introduction:
  the full command table, the config-file reference, the environment-variable
  table, alert-payload parsing rules, the REST endpoint table, the MCP tool
  list, and the architecture walkthrough all sat above the fold. Those moved to
  `docs/` (`cli.md`, `configuration.md`, `alerts.md`, `api.md`,
  `architecture.md`, `comparison.md`) and the README now leads with what the
  tool answers that `kubectl` does not.
- The docs site repeated the old "every hypothesis carries a calibrated
  confidence" claim; corrected to describe the adoption gate and the four CI
  gates.

### Removed

- **krew manifest and submission tooling.** Listing in the krew index requires
  a PR into `kubernetes-sigs/krew-index` and their review — an application
  nobody intended to file. `kubectl-investigate.yaml` and
  `hack/submit-krew.sh` are gone, along with the krew checks in
  `hack/check-version.sh`, which had been emitting four stale-sha256 warnings
  on every run for a submission that was never going to happen. The version
  check now reports 0 warnings.

  The kubectl plugin is unaffected: it only needs a binary named
  `kubectl-investigate` on `PATH`, which `make install-plugin` provides.

### Fixed

- **The release image could not be built by goreleaser.** The `dockers` stanza
  pointed at the top-level Dockerfile, which compiles from source — but
  goreleaser's build context holds only the binaries it just built plus
  `extra_files`, so the build died on `COPY NOTICE`. Split into
  `Dockerfile.release` (copies prebuilt binaries, used by goreleaser) and the
  existing Dockerfile (compiles from source, used by `docker build .` and the
  container smoke test). Caught by the first real tag, which is what a release
  rehearsal is for.
- **Incident memory matched every investigation against itself.** The live
  investigate path passes the saved record's *filename* to `memory.Similar`
  (it has the path in hand), while `Store.List` yields bare ids — so the
  self-exclusion compared `incident-123.jsonl` against `incident-123`, never
  matched, and every real investigation opened with a "similar past incident"
  note at 100% overlap pointing at itself. The "seen this before?" feature the
  roadmap calls the highest-value one for operational trust had been answering
  "yes, itself" since v0.8. Every unit test passed bare ids, so nothing caught
  it until an investigation ran against a live cluster. `Similar` now
  normalises any accepted reference form.
- **Redaction leaked through nested payloads and image references in text.**
  Real Kubernetes payloads are not flat: `deployment.state.conditions[]` is a
  list of objects whose `message` names the replicaset, and event messages
  quote the container image. The redactor rewrote string list items but passed
  nested objects through verbatim, and aliased images only under the `image`
  key. Both survived into a sanitised record. Found by sanitising the first
  live recording; every hand-authored scenario had flat payloads and no
  image-in-message events.
- **A unit test was overwriting the real user config.** `internal/diag` set
  `KUBECTIVE_HOME` — one character short of `KUBETECTIVE_HOME` — so the
  override silently never applied and every `go test ./...` run wrote
  `{"temperature": 5}` into the developer's actual
  `~/.kubetective/config.json`. That is the saturated temperature, so the test
  suite was quietly re-arming the calibration bug below on every run. Typo
  fixed, the config path pinned explicitly, and `internal/config` gained tests
  asserting both overrides apply by name — a misspelled env var in a test does
  not fail, it just escapes to `$HOME`.
- **Confidence calibration was degenerate and self-persisting.** Expected
  calibration error is `|confidence - accuracy|`, so on a suite the engine
  never fails the error-minimising policy is to answer 100% every time. The
  fit consequently ran to `T=5.0` — the floor of its own search grid — which
  saturates the sigmoid, and the result was written to
  `~/.kubetective/config.json` and loaded by every subsequent invocation. The
  `Dampen` safety net could not fire, because the degenerate fit reported
  ECE 0.0%. Adoption is now refused unless the suite contains incorrect
  predictions, the fit sits strictly inside the search grid, and it beats the
  default out-of-sample; the refusal and its reason are printed. Displayed
  confidences dropped from a uniform 100% to a realistic 89-98%.
- **A failing calibration run could still mutate engine config.** `benchmark`
  adopted and persisted the fitted temperature *before* the gate check, so a
  red suite rewrote the operating temperature anyway - contradicting the
  comment directly below it. Adoption now happens once, after the gate, in
  `adoptCalibration`.
- **Git evidence expired 48 hours after the incident.** The collector cut off
  at `time.Now()-48h` rather than the investigation window, so any incident
  older than two days silently lost its git attribution - including replayed
  ones, breaking the reproducibility guarantee. The cutoff is now anchored to
  `Window.Start`, with the clock used only when no window is supplied, and
  commits landing after the window closes are skipped.
- `TestGitCollectorFindsMatchingCommits` had been failing on `main` since
  2026-08-10: it built commits at fixed dates and asserted against the
  relative cutoff above. Same root cause; the test was right and the code was
  wrong. It now runs against an injected clock.
- The incident header card rendered with four mismatched widths against a
  50-character border, putting a stray `%` outside the box in the README's
  own example output. One constant, one row renderer.
- Hypothesis IDs now have a stated `<prefix>.<resource>` contract
  (`hypothesis.ValidID` / `SplitID`) with a conformance test running every
  analyzer's real output across the suite. The outranking rule silently
  depended on the format with nothing checking it.

### Fixed (pre-1.0.1, carried from Unreleased)

- The version-consistency gate no longer fails spuriously during the
  release window: a CI run that starts between a version-bump commit and
  the formula update (the release flow pushes main, tag, and formula in
  sequence) now passes while HEAD is the bump commit and the formula still
  pins the previous release; any older formula drift still fails.
- Smoke gate: the actions E2E and the deployment assertion retry the
  investigation until the recorded evidence carries the crash state,
  instead of racing the CrashLoopBackOff oscillation window.

## [1.0.0] - 2026-08-08

> **v1.0.0 GA declaration.** Three checklist items are **waived by owner
> decision** for this release, tracked for the next release:
>
> 1. **Calibration at scale**: 15 ground-truth points ship today, not 30
>    (the evaluation gate still passes: ECE within threshold, LOO-validated
>    temperature).
> 2. **Signed releases**: cosign keys + CI signing wiring remain open; the
>    goreleaser config is ready for them.
> 3. **External security audit**: a self-review is published instead
>    (`reports/security/review-v1.0.md`); third-party review is the first
>    stop on the next release.

### Added

- `v0.8` - Loki log collector (`--loki-url` / `KUBETECTIVE_LOKI_URL`):
  log evidence for the adaptive loop from Loki, silent degradation;
  incident memory v1 (`kubetective incidents similar <id>`, Jaccard
  overlap of failure shapes, "seen this before" note on every
  investigation); read-only web UI (`kubetective serve`: `GET /`,
  `GET /incidents/{id}`); self-telemetry (`GET /metrics`, expvar);
  GitHub Actions CI (build/vet/test/benchmark/evaluate gates);
  `dns-events-only` scenario (suite: 16 scenarios).
- `kubetective incidents search`: filter the incident store by target,
  cluster, analyzer, minimum severity, and time window
  (`--since`/`--until`), newest first (`--limit`); the linear-scan
  JSONL precursor to the indexed memory (roadmap v2).
- Container smoke test covers the full action-safety loop: preview plans
  the restart-pod action, `--apply` without `--yes` is rejected, and an
  approved apply deletes/recreates the pod and appends the audit record -
  all under the least-privilege RBAC (records persist across jobs via a
  PVC). Any gate failure fails the build.
- Record versioning contract: `record.Load` now rejects records written
  by a newer engine loudly (upgrade instead of silent mis-reads), with
  upgrade tests pinning older/no-meta/meta-version reads.
- Operational maturity: `kubetective serve` shuts down gracefully on
  SIGINT/SIGTERM and exposes pprof behind a `--pprof` flag.
- Dependency license report target (`make license-report`); CODEOWNERS
  and a pull request template.
- CLI target parsing accepts fully-qualified `kind/namespace/name`
  targets, the form incident records store.
- Completion webhook, opt-in and HMAC-secured (`webhook_url` +
  `webhook_secret`): a signed notification after every investigation in
  `X-Kubetective-Signature`; receivers must verify before parsing.
  Notification failure never fails the investigation.
- Structured logs (`--log-format json|text` or `KUBETECTIVE_LOG_FORMAT`)
  for investigations, HTTP requests, and action applies; byte-identical
  output when off.
- Evaluation report as a committed artifact (`reports/evaluation/latest.md`,
  `make report`): Action safety section + unsafe-action-rate = 0 gate.
- **Alert integrations (inbound)**: `kubetective alert pagerduty|grafana|slack`
  investigates from a webhook payload (stdin or `--file`), with **zero
  API keys**. Grafana `kubernetes_*` alert labels (unified + legacy
  shapes), PagerDuty incident titles / impacted services / Events API v2
  details, and Slack slash-command text (`deployment/checkout since=2h`)
  name the target; the `since=` window is honored (precedence: flag >
  payload > config > 30m). Payloads without a Kubernetes target fail with
  a readable message instead of guessing. Runs the same recorded,
  webhook-notified pipeline as `investigate`.
- **The uninstall test** (roadmap v1.0 #10): `hack/uninstall-test.sh`
  (CI job `uninstall-test`) clones fresh, builds per the docs, verifies
  both binaries, runs the offline benchmark, and asserts `doctor` fails
  without a cluster with an actionable message - never a stack trace.
- **Docs site**: `site/` (single-page static HTML, no framework)
  published to GitHub Pages by `.github/workflows/pages.yml` at
  https://gledilami.github.io/kubetective/ - install, quickstart,
  integrations, scoring, ops, security.
- **krew submission script**: `hack/submit-krew.sh` completes the
  plugin-index submission in one command - verifies release assets
  exist, fills the per-platform sha256 values, commits the manifest,
  and opens the krew-index PR. It refuses to run without real release
  assets (no placeholder hashes can ship).
- **Security hardening** (from the v1.0 self-review, the only finding):
  incident records are owner-only on disk (files 0600, store dir 0700;
  previously umask-dependent) with a regression test.

### Fixed

- `incidents similar --cluster` scoping was bypassed by incidents that
  carry no cluster id; untagged (legacy) records no longer leak into
  scoped queries.
- Container smoke gate: `--apply` outside the approval gate no longer
  selects the wrong recommended action when a preview plans several.
- `gofmt`, `go vet`, and `staticcheck` clean across the tree.

## [0.9] - 2026-08-08

### Added

- Config file (`kubetective.yaml` in the state dir): kubeconfig,
  context, namespace, since, prometheus/loki URLs, git repo, cluster id,
  LLM provider settings. Precedence: CLI flag > env var > config file
  > default. Known env vars: `KUBETECTIVE_HOME`, `KUBECTIVE_PROMETHEUS`,
  `KUBETECTIVE_LOKI_URL`, `KUBECTIVE_GIT_REPO`, `KUBECTIVE_CLUSTER_ID`.
- Real doctor (`kubetective doctor`): health checks for version, config
  file, calibration state, cluster connectivity, incident store,
  prometheus and loki reachability; non-zero exit on any failing check
  (CI-friendly).
- Multi-cluster memory: incidents are tagged with an anonymized cluster
  id (sha256 of the API server host) and
  `kubetective incidents similar <id> --cluster <id>` scopes the lookup;
  untagged (legacy) incidents stay comparable from any scope.
- Multi-cluster profiles: `clusters:` in `kubetective.yaml` holds
  per-context settings (kubeconfig, namespace, sources, cluster id, LLM
  fields) merged field-by-field over the top-level defaults.
- Container smoke test (`hack/smoke-container.sh`, CI job `smoke`): the
  distroless image runs `kubetective doctor` and a live crash-loop
  investigation in a kind cluster under the least-privilege RBAC from
  `deploy/rbac.yaml` — any permission gap fails the build.
- Packaging: distroless Dockerfile (non-root, `KUBETECTIVE_HOME`),
  goreleaser config (linux/darwin, deb/rpm, container, cosign, SBOM),
  krew plugin manifest for `kubectl investigate`.
- Least-privilege RBAC manifests: read-only cluster role (collector
  surface), namespaced write role for human-gated rollback/restart
  actions.

### Fixed

- MCP `serverInfo` reported the hard-coded version; now reports the
  engine version (`kubetective mcp` and `kubetective version` can no
  longer drift).
- README advertised a 12th analyzer that does not exist; corrected to
  11 (per-analyzer table still authoritative).

## [0.7] - 2026-08-08

### Added

- DNS-failure analyzer (coreDNS-down + DNS-event evidence, live kube-system
  fetch); liveness-probe-failure scenario (suite: 15 scenarios);
  `kubetective evaluate` markdown evaluation report (per-scenario,
  per-category accuracy, calibration, false-positive check - CI gate);
  calibration hardening: leave-one-out validation, confidence dampening
  (ECE > 10%), and real adoption of the validated temperature via
  `~/.kubetective/config.json`.

### Added

- REST server (`kubetective serve`): `POST /v1/investigate`,
  `GET /v1/incidents[/{id}]`, `/healthz`.
- MCP server over stdio (`kubetective mcp`): read-only tools
  (investigate, replay, list_incidents, read_incident, action_preview).
- Preview actions + human approval (`kubetective action <incident-id>`;
  `--apply <id> --yes`), audit records appended to incident files.

## [0.5] - 2026-08-07

### Added

- Optional LLM explainer: OpenAI-compatible providers, redacted digest-only
  input, constraint prompt, validated strict JSON output, `AI SYNTHESIS`
  rendering, graceful degradation.

## [0.4] - 2026-08-07

### Added

- Git collector (go-git) and GitOps collector (Flux + ArgoCD).
- Config-regression analyzer (the "who changed it" hypothesis).
- Risk-leveled, evidence-linked recommendations (read-only).

## [0.3] - 2026-08-07

### Added

- Adaptive collection loop (evidence requests → re-collect → re-analyze).
- Rule-based hypothesis engine (merge, rerank, outrank).
- PVC, service, HPA analyzers.

## [0.2] - 2026-08-07

### Added

- Evidence graph with typed edges, change detector.
- Prometheus collector (memory-metric evidence).
- Scheduling, node-pressure, probe analyzers; scoring calibration.

## [0.1] - 2026-08-07

### Added

- Evidence model, Kubernetes collector, OOM/CrashLoop/ImagePull analyzers.
- Timeline, record/replay (JSONL incident store), CLI text output.
- First benchmark scenarios and the scenario gate.

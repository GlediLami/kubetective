# Alerts

KubeTective reads an alert, investigates the workload it names, and can answer
where the alert was raised. The payload is parsed locally.

## One alert from the command line

```sh
kubetective alert alertmanager --file=alert.json
kubetective alert grafana --file=alert.json --format=json
echo '{...}' | kubetective alert pagerduty --reply
echo '{"text":"deployment/checkout since=2h"}' | kubetective alert slack
```

`--reply` posts the verdict (see below). `--exit-code` sets the exit code from
the verdict, see the [guide](guide.md#exit-codes-for-scripts).

The window is taken from `--since`, then the payload, then `kubetective.yaml`,
then 30 minutes.

## Receive webhooks

`kubetective serve` has the endpoint `POST /v1/alerts/{provider}`. The provider
is `alertmanager`, `grafana`, `pagerduty` or `slack`. **The endpoint does not
exist until you set a secret.**

```sh
export KUBETECTIVE_ALERT_TOKEN="$(openssl rand -hex 32)"
kubetective serve --listen :8080
```

Senders present the token as `Authorization: Bearer <token>`. For Alertmanager:

```yaml
receivers:
  - name: kubetective
    webhook_configs:
      - url: http://kubetective.kubetective.svc:8080/v1/alerts/alertmanager
        send_resolved: false
        http_config:
          authorization:
            credentials_file: /etc/alertmanager/secrets/kubetective/token
```

Keep your Slack or PagerDuty receiver as it is, and add this one next to it with
`continue: true` in the route. Grafana (contact point, authorization header) and
PagerDuty (webhook subscription, custom header) can send the same header.

The request returns at once and the investigation runs in the background, one at
a time. The same alert on the same target is investigated once in ten minutes. It is looked at again
before that when its `severity` label goes up, or when `startsAt` says that it was resolved in between.
Another alert on the same target is looked at too, because it can have another cause. Resolved alerts,
acknowledgements and notes are ignored. If 32 notifications wait already, the next one gets
the status 503, and Alertmanager sends it again.

This token protects only this endpoint. The rest of the server has its own,
`KUBETECTIVE_SERVER_TOKEN`, see the [API reference](api.md#login-and-limits).

## Where the answer goes

| Alert from | Answer | Needs |
|---|---|---|
| PagerDuty | A note on the incident | `KUBETECTIVE_PAGERDUTY_TOKEN` (REST API key) and `KUBETECTIVE_PAGERDUTY_FROM` (email of a PagerDuty user) |
| Alertmanager, Grafana | The Slack thread of the alert | `KUBETECTIVE_SLACK_TOKEN` and `KUBETECTIVE_SLACK_CHANNEL` (the channel id) |
| Slack command | The channel where it was typed | `KUBETECTIVE_SLACK_SIGNING_SECRET` for `serve` |

The Slack token is a bot token with the scopes `chat:write` and
`channels:history` (`groups:history` for a private channel). The bot must be in
the channel. KubeTective looks for a message of the last 15 minutes that names
the alert and answers below it. If it finds none, it posts to the channel.

The same settings can be in `kubetective.yaml` under `alerts:`, see
[configuration](configuration.md).

### What the answer says

The first line names the alert. An alert that fires is never answered with "nothing
is wrong". If all pods are healthy, the answer says what was found and what was not
checked:

```
HighLatency is firing. No Kubernetes fault found on deployment/prod/checkout.
Not checked: Prometheus (access denied), application metrics
Cluster: prod-eu
Record: incident-1798638787-checkout
```

KubeTective reads the memory and CPU of containers. It does not read latency, error
rates or traces, so application metrics are always in this list.

If the cause fits the alert, the answer calls it the cause:

```
KubeDeploymentReplicasMismatch is firing.
deployment/prod/checkout: IMAGEPULLBACKOFF
Cause (89%): Image pull failure: ImagePullBackOff (Back-off pulling image)
  + image pull failure (ImagePullBackOff)
  + error: Back-off pulling image
  + image: registry.invalid/checkout:v9
Who acts: unclear. The image cannot be pulled, and the reason was not recorded.
Not checked: Prometheus (access denied)
Next: find out why image registry.invalid/checkout:v9 cannot be pulled: kubectl describe pod checkout-abc12-x1 -n prod
Check: kubectl rollout status deployment/checkout -n prod
Cluster: prod-eu
Record: incident-1798638787-checkout
```

If the problem is of another kind than the alert, the answer says so:

```
CPUThrottlingHigh is firing.
deployment/prod/checkout: IMAGEPULLBACKOFF
Found on the same workload and may not be why the alert fires (89%): Image pull failure: ImagePullBackOff (Back-off pulling image)
  + image pull failure (ImagePullBackOff)
  + error: Back-off pulling image
  + image: registry.invalid/checkout:v9
Who acts: unclear. The image cannot be pulled, and the reason was not recorded.
Next: find out why image registry.invalid/checkout:v9 cannot be pulled: kubectl describe pod checkout-abc12-x1 -n prod
Check: kubectl rollout status deployment/checkout -n prod
Cluster: prod-eu
Record: incident-1798638787-checkout
```

This works for the common workload alerts of kube-prometheus, such as
`KubePodCrashLooping`, `KubePodNotReady`, `KubeJobFailed` and `CPUThrottlingHigh`, and for
`KubeNodeNotReady`, `KubeNodeUnreachable`, `KubeNodeReadinessFlapping` and `KubeNodePressure`.
KubeTective cannot know what your own alerts mean. For them the answer stays neutral:

```
HighLatency is firing.
deployment/prod/checkout: IMAGEPULLBACKOFF
Found on the same workload (89%): Image pull failure: ImagePullBackOff (Back-off pulling image)
  + image pull failure (ImagePullBackOff)
  + error: Back-off pulling image
  + image: registry.invalid/checkout:v9
Who acts: unclear. The image cannot be pulled, and the reason was not recorded.
Next: find out why image registry.invalid/checkout:v9 cannot be pulled: kubectl describe pod checkout-abc12-x1 -n prod
Check: kubectl rollout status deployment/checkout -n prod
Cluster: prod-eu
Record: incident-1798638787-checkout
```

An alert that names only a namespace gets "Found in the same namespace". If the
target could not be read, there is no verdict:

```
HighLatency is firing.
deployment/payments/a: no verdict, the target could not be read
Not checked: deployments (access denied), pods (access denied), services (access denied), 1 more
Cluster: prod-eu
Record: incident-1798636979-a
```

If the target does not exist, the answer is only that:

```
HighLatency is firing.
deployment/checkout does not exist in namespace prod
Cluster: prod-eu
Record: incident-1798636968-checkout
```

- **Who acts** says whether the owner of the workload, the setup of the cluster or the platform
  has to do something. It is `unclear` when the facts do not settle it, as above. See the
  [guide](guide.md#who-acts) before you forward it. If you set
  [`owner_keys`](guide.md#the-name-of-the-owner) and the workload names an owner, there is a line
  `Owner`.
- **Check** is a command that only reads. Run it after the fix.
- **Not checked** is a short list of sources that failed or gave nothing, and of what
  [your account may not read](guide.md#with-access-to-one-namespace), such as
  `Argo CD (access denied)`. The full list is under `EVIDENCE GAPS` in the report.
- **Cluster** is your `cluster_id`, or else the [context](configuration.md#which-cluster-is-used). The
  name of a context can hold a user, an account number, a project or an address. So it is
  shown only when it is one plain word, such as `prod-eu`. From the context of an EKS or GKE
  cluster only the name of the cluster is shown. In all other cases, and inside a pod, the
  line is missing. Set [`cluster_id`](configuration.md#settings-file) or
  `KUBETECTIVE_CLUSTER_ID` to choose the name. It is shown as you wrote it.
- A Slack command has no alert, so its answer starts with the target.

The name of an alert is text from outside. It is cut to 80 characters, and signs that
could make a link or a mention are removed.

### Many alerts, one answer

Alertmanager and Grafana put many alerts into one notification. KubeTective investigates every
target that it names, and gives one answer:

```
5 alerts are firing for 4 targets. The causes below explain 3 of them, and maybe 1 more.

Common cause (92%): service/prod/db is down
Behind it is deployment/prod/db: Image pull failure: ImagePullBackOff (Back-off pulling image) (89%)
Who acts: unclear. The service db is down, because its pod db-abc12-x1 is not ready. The image cannot be pulled, and the reason was not recorded.
Next: look at service/prod/db first: kubetective investigate service/db -n prod
Explained (3):
  - KubeDeploymentReplicasMismatch on deployment/prod/orders
  - KubeDeploymentReplicasMismatch on deployment/prod/billing
  - KubeDeploymentReplicasMismatch on deployment/prod/db: this is what the others need
Maybe explained (1):
  - CheckoutErrorRate on deployment/prod/billing: the meaning of this alert is not known

Not explained (1):
  - HighLatency on deployment/prod/shop: no Kubernetes fault was found

Cluster: prod-eu
Record: incident-1798643364-db
```

- **Explained** needs two things. The facts of that target name the common cause, and the alert is
  known to be about such a problem. That the alerts fire at the same time is no reason.
- **Maybe explained** means that the target has this cause, but the alert can mean something else.
  This is so for your own alerts, for an alert that names only a namespace, and for a pod that
  is ready again.
- **Not explained** has a reason for each alert: another cause, no fault, a target that could not
  be read, or a pod that just started, so it is too early to say.

A common cause is a service that is down, a registry that does not answer, an image, an admission
webhook, a policy, a quota, a volume that is full, a provisioner of volumes that does not run, a scheduler that looks at no pod, a ConfigMap or Secret that
does not exist or lacks a key, a LimitRange whose limit evicts the pods, or a node. The namespace is part of
the name, so a Secret that is missing in two namespaces is two causes. For a node the text is the one of
[`investigate node`](guide.md#nodes). Two targets have to name it, or one target and the
workload behind the service.

One answer covers 10 targets and takes about two minutes. Pods of one ReplicaSet or StatefulSet
count as one target. What did not fit is listed as not looked at. It is investigated when the
notification is repeated.

`kubetective alert` prints this answer first, and the report about the first target below it. The
JSON has it in [`alert_group`](api.md#the-result-shape). `--exit-code` uses the worst verdict,
and 3 if a target was not investigated and no verdict is at the threshold.

### Later alerts with the same cause

One broken thing often raises several notifications within minutes. For 15 minutes after a full
answer, `serve` answers a new alert with the same cause in a few lines:

```
KubePodNotReady is firing.
deployment/prod/e: NOT READY
Same cause as before (94%): Node node-7 is not ready
Answered at 12:00 UTC, record incident-1-a.
```

- Each of these targets is still investigated. Only the text is shorter.
- A new problem in the same notification is always written out.
- A cause gets five short answers in Slack. The fifth says that later ones come only when they say
  something new. A short answer that could not be sent does not count.

After the fifth, only this is posted:

```
Same cause as before: node node-7 is not ready
Answered at 12:00 UTC, record incident-1-a.
Also affected:
  - KubePodNotReady on deployment/prod/c
```

- A workload that was not named yet is named. In a long list, the first eight alerts have a line and
  up to 50 more targets have their name. The text says when there are more.
- An alert on a known workload is posted when its `severity` label or the severity of the fault went
  up, when the cause reads different, when the alert was resolved and fires again, when one more alert
  with the same name fires, or when nobody knows what the alert means. Such a line begins with `New:`.
- "The cause reads different" is about the object and the reason. Another pod name, count, age or time
  is not new, and neither is a state that changes by itself, such as `ErrImagePull` and
  `ImagePullBackOff`. A crash loop that turns out to be out of memory is not new either, but `OOMKilled`
  after another error is.
- That an alert fires again is read from `startsAt`, which Alertmanager and Grafana send. You do not
  need `send_resolved`. An alert that flaps gets a line each time.
- Two alerts with one name can be about two disks of a node, or about two containers of a pod. Their
  labels tell them apart. Each of them gets an answer, and the answer names the disk or the container.
- An alert that is known to be about something else always gets an answer.
- Alertmanager can cut alerts off (`max_alerts`). Then every answer says how many are missing.
- Another alert about the same fault gets no answer when its workload was named less than ten minutes
  ago.
- A PagerDuty incident always gets its own note. A Slack command always gets the full answer.
- `serve` keeps this in memory. After a restart the full answer comes once more.

### When the server stops

`serve` takes an alert with status 202 and investigates it later. When it gets a SIGTERM, it takes no
more alerts and answers the ones that wait. These answers go to the Slack channel and not to the thread
of the alert, because looking for the thread can take ten seconds. There are 25 seconds for all of them,
because Kubernetes gives a pod 30 seconds. What is not answered by then is in the log, with the names of
the alerts and their targets:

```
time=2026-12-30T17:34:45.281+01:00 level=WARN msg="alert not answered" provider=alertmanager alerts=KubePodNotReady targets=deployment/prod/web error="context canceled"
```

The stop can also cut off the reply of Slack after the answer went out. Then the line says `not sure if
the answer to this alert was posted`. Look into the channel.

An investigation can take longer than 25 seconds. A larger `terminationGracePeriodSeconds` does not
change the limit. After a crash or a SIGKILL there is no line in the log. Alertmanager sends an alert
that still fires again after its `repeat_interval`.

### Link to the console

Set `KUBETECTIVE_BASE_URL` (or `alerts.base_url`) to the address where people open the
[web console](api.md#web-console). The answer then ends with a link to the incident:

```sh
export KUBETECTIVE_BASE_URL=https://kubetective.example.com
```

In Slack the link is below the text. In PagerDuty it is the last line, for example
`Report: https://kubetective.example.com/incidents/incident-1798638787-checkout`.
The URL must start with `http://` or `https://`. It must not hold a password, a query
or a fragment. With a wrong URL, `serve` does not start and `alert --reply` stops.

The console finds the incident only if it reads the same records. That is so for
answers from `serve`. For `alert --reply` on another machine, leave the setting out.

### What leaves the cluster

Secrets, tokens, URLs and IP addresses are removed from the answer. Names of
workloads, images and services are not. The cause can quote a line of the application log,
after the same filter. Of the labels of an alert, the answer can have the values of `alertname`,
`container`, `persistentvolumeclaim`, `mountpoint` and `device`, and the names of its targets. Post
only to channels that may see them.

`kubetective changes --slack` names only known tools as the author of a change. The name of any other
[field manager](guide.md#what-changed) can be the name of a person, so it stays out.

The [name of an owner](guide.md#the-name-of-the-owner) can be a person or an address. It is
in the answer only when you set `owner_keys` in the [settings](configuration.md#settings-file) or
`KUBETECTIVE_OWNER_KEYS`.

## How the target is found

| Provider | Read from |
|---|---|
| Alertmanager, Grafana | Labels of every firing alert: `exported_pod`, `pod`, `deployment`, `statefulset`, `daemonset`, `job_name`, `cronjob` and the `kubernetes_*` forms, then `namespace`. For alerts about a node `node` |
| PagerDuty | The incident title, for example `deployment/checkout in namespace prod`, then the service name |
| Slack | The command text: `deployment/checkout ns=prod since=2h` |

**Alerts about a node.** These lead to the node, and never to the exporter that reported them:

- Alerts whose name begins with `KubeNode` or `Kubelet`, such as `KubeNodeNotReady`.
- Alerts of the node exporter, such as `NodeFilesystemSpaceFillingUp`, `NodeMemoryHighUtilization` and
  `NodeClockSkewDetected`. Your own rules count too when their label `job` names the node exporter.
- An alert with another name, when `node` is the only label that names something. If a pod or a
  workload is named too, that is the target, because many alerts say on which node a pod runs.

The node is looked up in this order:

1. The label `node`.
2. A node of the cluster with the name or the address in `instance`.
3. A node with the name in `nodename`.
4. The node on which the pod of the exporter runs.

Steps 2 and 3 read the list of nodes. If no node is found, nothing is investigated, and the answer
says why:

```
NodeClockSkewDetected is firing. It was not investigated: it is about a machine, and no node of this cluster has the name or address in its labels.
```

This is so for a machine that is not part of the cluster. `KubeletDown` names no node, because it means
that Prometheus sees no kubelet at all. If it comes alone, the payload is refused with this reason.
In text write `node/NAME`.

A payload that names no Kubernetes target is refused with a message. A label counts only if
its value can be the name of a Kubernetes object: small letters, digits, dots and dashes.
Otherwise the next label is used. An alert with such a namespace is not investigated, because
the target would be searched in the wrong place.

## Without alerts: a scheduled scan

[deploy/scheduled-scan.yaml](../deploy/scheduled-scan.yaml) scans the cluster every
ten minutes and posts new problems to a Slack channel. Each problem is posted once.
If it was gone for an hour and comes back, it is posted again. New [risks](guide.md#risks) are
posted too, in a list of their own. A failure that began [a moment ago](guide.md#too-early-to-say) is
posted when it is old enough and still there. The scan runs with `-A`, so
the Job fails when it may not read all namespaces. Without `-A` it would scan one namespace
and stay silent about the others.

```sh
kubectl apply -f deploy/rbac.yaml
kubectl -n kubetective create secret generic kubetective-slack \
  --from-literal=token=xoxb-... --from-literal=channel=C0123456789
kubectl apply -f deploy/scheduled-scan.yaml
```

The token needs the scope `chat:write`, and the app must be in the channel. If Slack
does not answer, the scan fails and the next one posts the same problems. The volume
keeps the list of reported problems. It holds the names of the workloads and when they were seen.
It holds no causes and no log lines.

The scan reads the log of the broken pods, but no log line goes to the channel. The cause is
there without the quote, for example "Application crash loop: container exits repeatedly". Add
`--slack-logs` to the arguments if the channel may see the line. Secrets, addresses and emails are
then filtered by pattern first, and that can miss something. The replies to alerts do quote the log.

The scan also prints its result, with the quote, so the log of the scan pod has it. With
`--no-logs` the scan reads no log at all, and the causes are less exact.

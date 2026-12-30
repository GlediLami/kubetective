# How KubeTective compares

I write KubeTective, so read this with that in mind. The facts about other tools come
from their documentation and source code on 29 December 2026. I did not run them side
by side. If something is wrong or old, please open an issue.

A longer comparison with k8sgpt is on the
[docs site](https://gledilami.github.io/kubetective/compare/k8sgpt/).

| | How it works | Good at | Different from KubeTective |
|---|---|---|---|
| `kubectl` and grep | You read the state, events and logs | Everything, if you have the time | You connect the facts yourself |
| LLM chat or a coding agent | A model reads what you paste, or what it gets over MCP | Explaining, and questions nobody planned for | The answer can differ each time |
| [k8sgpt](https://github.com/k8sgpt-ai/k8sgpt) | Analyzers in Go. A model explains the findings with `--explain` | A wide check of the cluster, many resource kinds, an operator | Lists errors per resource. No ranking with visible points |
| [HolmesGPT](https://github.com/HolmesGPT/holmesgpt) | An agent. A model decides what to look at next | Problems no rule covers, many data sources, can read GitHub and Argo CD | Needs a model |
| [kwatch](https://github.com/abahmed/kwatch) | Runs in the cluster and sends messages | Alerts all the time, follows a failure to its cause and shows what changed | Runs as a service in the cluster. Not under an open source licence since 2.0 |
| [Radar](https://github.com/skyhook-io/radar) | A visual interface for the cluster, with an MCP server | Looking around: topology, timeline, Helm, GitOps, audits | An interface first, not a verdict with a score |

## What KubeTective does that I did not find in the others

- Every point of the score is printed, and each one leads to the raw facts behind it.
- An investigation is a file. Replaying it gives the same verdict.
- The tests remove the deciding evidence and check that the verdict changes. They also
  add 500 unrelated facts and check that it does not.
- `kubetective sanitize` removes names and secrets from a recording and checks that the
  verdict stays the same.

## What the others do better

- **k8sgpt** covers more resource kinds, for example those of the Operator Lifecycle
  Manager. It has external analyzers that can run any code, and an operator that can repair some image errors
  (alpha, off by default).
- **HolmesGPT** reads many more systems than Kubernetes.
- **kwatch** reacts at once. A scheduled `kubetective scan` finds out minutes later.
- **Radar** shows the whole cluster. The KubeTective console shows one incident.

## What leaves your machine

KubeTective needs no model and no account, and it sends no telemetry. If you turn on the
optional model, it gets the causes, the score lines and the changes. That text is
filtered for secrets and addresses first, and log lines are left out. A cause that quotes the
log goes out without the quote.

`scan --slack` leaves the quote out too, unless you add `--slack-logs`. Replies to alerts and
the comment on a pull request can quote a log line. An agent that uses the MCP server gets
log lines too, in the short answer as well, and so does the model behind it.

---
title: Linking an OOMKill to the commit that caused it
published: false
description: How to get from OOMKilled to the change behind it. First by hand with kubectl and git, then with a rule-based tool, and where that tool gets it wrong.
tags: kubernetes, devops, sre, git
canonical_url: https://gledilami.github.io/kubetective/articles/oomkill-to-commit/
ai_disclosure_level: some_ai
---

`kubectl describe pod` tells you that a container was OOMKilled. That is the symptom. The next question is almost always the same. What changed?

The answer is often a commit, and `kubectl` does not know about commits. So you open a second window and compare timestamps by hand.

This post shows how to do that by hand. Then it shows how I automated it in [KubeTective](https://github.com/GlediLami/kubetective), an open source tool I write. It also shows where the tool gets it wrong.

## The incident

I staged this one on a test cluster and recorded it. It is not a production outage.

A deployment has a memory limit of 256Mi. It fills a cache when it starts. A commit raises the cache from 64MB to 512MB. The commit message says "raise warm cache 64MB -> 512MB for hit rate". Nobody touches the limit.

The new pod is created one second after the commit. Eighteen seconds later its container has restarted twice and is OOMKilled again. In the recording the process is `stress`, which stands in for the cache.

## By hand

First, get the time and the reason of the last kill.

```sh
kubectl -n prod get pod <pod> \
  -o jsonpath='{range .status.containerStatuses[*]}{.name}{"\t"}{.lastState.terminated.reason}{"\t"}{.lastState.terminated.finishedAt}{"\n"}{end}'
```

If the container has not restarted yet, look at `.state.terminated` instead of `.lastState.terminated`.

Second, see when the current version was rolled out.

```sh
kubectl -n prod get replicasets --sort-by=.metadata.creationTimestamp
```

Third, list the commits that touched the manifests of this workload before that time.

```sh
git log --format='%h  %cI  %an  %s' --until='2026-08-16T11:35:31Z' -5 -- apps/checkout/
```

Fourth, read the diff.

```sh
git show <commit>
```

The fourth step is the one that matters. A commit that landed just before the failure is a suspect. The diff tells you if it could have done it. Here it can. A 512MB cache does not fit in 256Mi.

## With a tool

KubeTective does the first three steps. You point it at the workload and at a checkout of your manifests.

```sh
kubetective investigate deployment/checkout -n prod --git-repo ~/code/manifests
```

This is the output for the recorded incident, cut after the evidence. The recording is anonymised, so the names are generic and the commit hash is all zeros.

```text
╭──────────────────────────────────────────────────╮
│ INCIDENT: deployment/ns-1/workload-1             │
│ Status: OOMKILLED                                │
│ Severity: HIGH                                   │
│ Confidence: 97%                                  │
╰──────────────────────────────────────────────────╯

ROOT CAUSE
  Configuration regression: commit 0000000 (workload-1: raise warm cache 64MB -> 512MB for hit rate) preceded the failure

EVIDENCE
  ✓ commit 0000000: workload-1: raise warm cache 64MB -> 512MB for hit rate (+30)
  ✓ commit 0 min before onset (+25)
  ✓ workload observed changed in window (+10)
  ✓ mechanism: failure follows the change (+30)
```

There is no AI model in this verdict. It is a sum of fixed weights.

## How the score works

Each rule adds points when it finds its evidence.

| Evidence for "a commit did this" | Points |
|---|---|
| A commit touched a file of this workload | 30 |
| The commit is at most 30 minutes older than the failure | 25 |
| The workload is failing | 30 |
| The cluster shows the workload was created or updated | 10 |
| **Total** | **95** |

The plain memory explanation is scored too, on the same scale.

| Evidence for "it ran out of memory" | Points |
|---|---|
| The container was OOMKilled | 20 |
| A memory limit is set | 15 |
| It happened again after a restart | 10 |
| The kill is inside the time window | 27 |
| **Total** | **72** |

95 beats 72, so the commit is reported as the cause. Both explanations are true. The commit is the more useful one, because you can revert it.

The percentage comes from the total. The formula is `1 / (1 + e^(-total / 26))`. A total of 95 gives 97%. A total of 72 gives 94%. This is a score, not a probability that the commit is guilty.

You can check that the commit carries the verdict. Remove the commits from the recording and replay it. The answer changes to "Memory exhaustion" at 94%. The test suite does this on every run.

## Which commits it looks at

The rules are simple.

- It reads the branch that is checked out, up to 200 commits back.
- It goes back 48 hours before the start of the time window. The window is 30 minutes by default.
- A commit counts when a changed file has the workload name in its file name, or sits in a folder with that name.
- If several commits match, only the newest one is used.
- The time is the committer time.

## Where it is wrong

**Time is not proof.** The tool does not read the diff. I changed the commit message in the recording to "fix a typo in a comment" and replayed it. It still said 97%. Any commit to the right file in the right half hour gets the full score. You still have to do the fourth step.

**Old commits can win.** I moved the commits in the recording to 40 minutes before the kill. They lost the 25 points, and the memory explanation won with 72 against 70. That is close. For a plain crash loop it goes the wrong way. One test case has a harmless commit 52 minutes before the first crash. The crash loop gets 55 points and the commit gets 70. The tool blames the commit at 94%. That is a known failure and it is still open.

**It needs the files.** Without a Git checkout of the manifests there is no commit to name. If your change is in a shared `values-prod.yaml`, the name match does not find it. A shallow clone has no history to search.

**Commit time is not deploy time.** If a change is merged in the morning and synced in the evening, the 30 minute rule does not see it.

The test suite has 31 incidents. Most are written by hand. Six were recorded on a real cluster. Version 1.1 gets 27 of the 31 right, and I wrote parts of it with the failing cases in front of me. So this number does not tell you how it does on your cluster. The four misses stay in the suite and are printed. You can run it yourself with `kubetective benchmark`.

## Try it

Version 1.1.0 has a demo that needs no cluster. It runs the same engine on a similar incident that ships in the binary.

```sh
brew install gledilami/kubetective/kubetective
kubetective demo commit
```

To replay the exact recording from this post, use the repository.

```sh
git clone https://github.com/GlediLami/kubetective.git
cd kubetective
make build
bin/kubetective replay scenarios/live-oom-config-regression/record.jsonl
```

The recording is a text file. You can open it, change a line and replay it. That is how I got the numbers above.

If you have an incident that it gets wrong, I would like to see it. The [issue tracker](https://github.com/GlediLami/kubetective/issues) is open.

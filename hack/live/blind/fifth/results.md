# Blind test for v1.8: the results

First run, on 2026-12-31, with the released v1.8.0 on kind (Kubernetes 1.36.1, 5 nodes). All 18 incidents
showed. None was changed or run twice. Graded with the rules in [answers.md](answers.md). If an answer fits
two grades, the lower one counts. The raw answers are in [out/b180](out/b180).

## Set A: 9 faults and 3 healthy ones, like the older sets

| | right | partly | wrong | unclear | none |
|---|---|---|---|---|---|
| Cause (12) | 7 | 2 | 3 | | |
| Who acts (9 that are broken) | 4 | | 0 | 5 | 0 |
| Next step (9 that are broken) | 4 | 1 | 3 | | 1 |

No false alarm on the 3 healthy ones.

| # | Cause | Who acts | Next step | What it said |
|---|---|---|---|---|
| 01 | wrong | right | wrong | the backend of the webhook refused the connection. It runs, and its certificate is not trusted |
| 02 | right | | | nothing wrong |
| 03 | right | right | right | mime.types is missing at /etc/nginx, and ConfigMap docs-nginx does not have it |
| 04 | wrong | unclear | none | "unknown (autoscaling does not work)", on a Deployment that does not exist |
| 05 | right | right | right | the command does not exist in the image |
| 06 | right | | | nothing wrong |
| 07 | partly | unclear | wrong | names the changed path of the liveness probe, and quotes the readiness probe as the reason |
| 08 | wrong | unclear | wrong | "Readiness probe failed", nothing about the name that is not resolved or hostNetwork |
| 09 | right | right | right | since the change of the user, the process may not use /keys/signing.key |
| 10 | partly | unclear | partly | the raw scheduler message. It does not say that the volume and the node selector conflict |
| 11 | right | unclear | right | the finalizer messaging.acme.example/cleanup |
| 12 | right | | | nothing wrong |

## Set B: what is new in 1.8

| | right | partly | wrong | unclear | none |
|---|---|---|---|---|---|
| Cause or list (6) | 5 | 1 | 0 | | |
| Who acts (5, not the list) | 4 | | 0 | 0 | 1 |
| Next step (5, not the list) | 2 | 2 | 0 | | 1 |

| # | Cause | Who acts | Next step | What it said |
|---|---|---|---|---|
| 13 | right | none | none | the taint maintenance, as a NOTE without a side or a step |
| 14 | right | right | partly | the container runtime does not answer. The step says to check it, not to start it |
| 15 | right | | | all five changes, with REDIS_HOST of cart |
| 16 | right | right | right | budget basket-api blocks, import-fix is lost |
| 17 | partly | right | right | ConfigMap common-env, four times. Nothing says that it is one cause |
| 18 | right | right | partly | both faults, not joined, and the node is not blamed. The step for smtp-relay only says to check the rollout |

## The same incidents with v1.7.0

v1.7.0 ran at the same moment on set A. Only the cause is graded.

| | right | partly | wrong |
|---|---|---|---|
| v1.7.0 | 7 | 2 | 3 |
| v1.8.0 | 7 | 2 | 3 |

The 12 answers are the same, word for word ([out/b170](out/b170)).

## What makes the numbers less reliable

- The set is small. One incident of set A is 8 points of 100.
- The author had read parts of the guide of v1.8 before writing set B, with the tables of what
  `investigate node` and `upgrade-check` find. So set B is less blind than set A, and 13, 14 and 16 may be easier
  than what a cluster would show.
- The author also graded the answers.
- 01: the first call of the webhook was refused, and all later ones failed because of the certificate. The ReplicaSet
  keeps the first message in its condition, and the newer one was only in the events. A real cluster can do the same.
- 04: "wrong" follows from the rule that "unknown" is wrong. By its own description it could also be partly.
- 04: `run.sh up` said that it does not show, because the check looked for a wrong text. The check was corrected and the
  fault was confirmed with kubectl before the commit and before the first run.
- 14 could not be tried before the commit, because it would have disturbed the other incidents. It showed at once.
- 05, 11, 17 and 18 have next steps with an alternative ("or"). Only the first one counts, as the rules say. In 17 the line
  "details: kubetective investigate" counts as the command that shows whether the fix worked.

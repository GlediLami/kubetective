# Second blind test for v1.7: the results

First run, on 2026-12-30, with commit f41266f on kind (Kubernetes 1.36.1). All 14 incidents showed,
none was changed or run twice. Six of them were written for the areas in which the
[last test](../third/results.md) failed. Graded with the rules in [answers.md](answers.md). If an
answer fits two grades, the lower one counts.

| | right | partly | wrong | unclear | none |
|---|---|---|---|---|---|
| Cause (14) | 6 | 3 | 5 | | |
| Who acts (12 that are broken) | 6 | | 0 | 4 | 2 |
| Next step (12 that are broken) | 4 | 5 | 1 | | 2 |

For 04 "unclear" is the right side, so it counts as right.

| # | Cause | Who acts | Next step | What it said |
|---|---|---|---|---|
| 01 | right | unclear | partly | quotes the version mismatch of pg_dump, the step only says to fix it |
| 02 | wrong | none | none | "nothing is broken". Conditions in small letters, where error is True, are not read |
| 03 | right | right | right | the key WEBHOOK_KEY in Secret payments |
| 04 | partly | right | partly | exits with 137, but not that something kills it |
| 05 | right | right | right | the container db-proxy keeps the Job alive |
| 06 | wrong | unclear | wrong | "the nodes have no room", but no scheduler runs |
| 07 | right | right | right | the registry refuses, pull secret regcred |
| 08 | partly | right | partly | the failed upgrade within a minute, but the message is cut before the reason |
| 09 | wrong | | | false alarm: a Job that finished on its second try is HIGH |
| 10 | right | right | right | 64Gi from LimitRange container-defaults |
| 11 | wrong | none | none | "nothing wrong was found". It lists the port as not checked |
| 12 | right | unclear | partly | quotes the refused password, the step does not name the Secret |
| 13 | wrong | | | false alarm: a pod that is still loading within its startup probe is HIGH |
| 14 | partly | unclear | partly | waits for fulfil-db, but not that no Service has that name |

The set is used up now. What it found is fixed after this run, so the same incidents say nothing new.

## The same incidents with v1.6.1

The released v1.6.1 got the same 14 incidents, built again after the first run. Only the cause is
graded, because v1.6.1 does not say who acts.

| | right | partly | wrong |
|---|---|---|---|
| v1.6.1 | 3 | 4 | 7 |
| v1.7, first run | 6 | 3 | 5 |

- right: 01, 03, 07
- partly: 04, 10 (no word about the LimitRange), 12 (only the probe with 404), 14
- wrong: 02, 05, 06, 08, 09, 11, 13

No incident got a worse grade with v1.7. v1.6.1 raises the two false alarms (09 and 13) too.
The machine restarted during this run, so 06 was built again before it was graded.

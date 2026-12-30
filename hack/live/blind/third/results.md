# Blind test for v1.7: the results

First run, on 2026-12-30, with commit aed36ba on kind (Kubernetes 1.36.1). All 24 incidents showed,
none was changed or run twice. Graded with the rules in [answers.md](answers.md). If an answer fits
two grades, the lower one counts.

| | right | partly | wrong | none or unclear |
|---|---|---|---|---|
| Cause (24) | 13 | 4 | 7 | |
| Who acts (21 that are broken) | 7 | | 1 | 13 |
| Next step (21 that are broken) | 2 | 8 | 3 | 8 |

| # | Cause | Who acts | Next step | What it said |
|---|---|---|---|---|
| 01 | right | right | partly | Pod Security level restricted. The step does not name the Deployment |
| 02 | wrong | none | none | "nothing is broken". A phase without conditions is not read |
| 03 | right | unclear | partly | quotes the read-only file system, and says only "check the last rollout" |
| 04 | right | right | partly | webhook image-rules blocks, usage-notes does not |
| 05 | right | | | quiet, the old restart is named as over |
| 06 | wrong | none | none | "nothing is broken". The failure was younger than 5 minutes and was held back without a word |
| 07 | right | right | right | NetworkPolicy baseline, port 53 |
| 08 | right | unclear | partly | the renewal is late. The missing issuer is not named |
| 09 | wrong | none | none | "nothing wrong was found", although Forbid skips every run |
| 10 | right | unclear | none | the bucket and AccessDenied |
| 11 | wrong | unclear | partly | "cannot bind", nothing about the provisioner |
| 12 | wrong | none | none | as 06 |
| 13 | partly | right | wrong | "Readiness probe failed:" without the address that times out |
| 14 | partly | **wrong** | partly | out of memory at 32Mi, but the limit is from a LimitRange. It named the workload owner |
| 15 | right | | | quiet |
| 16 | partly | unclear | none | the Job, but not the failed sync |
| 17 | right | unclear | wrong | quotes the config error, and then points to a harmless rollout |
| 18 | right | right | partly | the webhook and its backend |
| 19 | right | unclear | right | no load balancer controller |
| 20 | right | right | none | the image and the SearchCluster |
| 21 | right | | | quiet, both are listed as paused or manual |
| 22 | wrong | none | none | as 06 |
| 23 | wrong | unclear | wrong | "Readiness probe failed:", nothing about DNS |
| 24 | partly | right | partly | the taint unreachable, not that the node stopped reporting |

The set is used up now. What it found is fixed after this run, so the same incidents say nothing new.

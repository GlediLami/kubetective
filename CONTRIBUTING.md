# Contributing to KubeTective

Thanks for contributing! This document covers the development workflow, the
contribution rule for analyzers, and how to cut a release.

## Development

Requirements: Go ≥ 1.27.

```sh
make build    # bin/kubetective + bin/kubectl-investigate
make test     # all unit tests
make vet
make fmt
```

Tests run without a cluster: collectors use fake clientsets, and the scenario
suite replays recorded incidents. A live kind cluster is only needed for
manual end-to-end checks (`kubectl investigate <resource>`).

## Send an incident

A real incident is the most useful contribution, above all one that KubeTective gets wrong.

The short way is `kubetective report <incident-id> --cause "what it really was"`. It writes a
copy without names and prints a link to a filled-in issue.

To send it as a test in a pull request:

```sh
kubetective scenario new <incident-id> --name <short-name>
```

This replaces names, scrubs free text and writes a draft to `scenarios/<short-name>/`. Read
`record.jsonl` before you share it. Then put the real cause in `scenario.yaml`, because the
draft only holds what the engine thinks. Run `kubetective benchmark` and open a pull request.
A scenario that fails is welcome.

## The analyzer contribution rule

Every new analyzer ships with a **scenario** that proves it:

1. Implement `analyze.Analyzer` - see `internal/analyze/` for worked examples
   (crashloop is the smallest; configregression shows multi-evidence scoring).
2. Register it in `internal/cli/root.go` (`ar.Register(...)`).
3. Create `scenarios/<name>/` with:
   - `record.jsonl` - the recorded observations the analyzer activates on
     (the incident record format; generate it with a real investigation and
     trim, or handcraft from an existing scenario),
   - `scenario.yaml` - ground truth: `root_cause`, `top_hypothesis_category`,
     `min_score`, `expected_finding_analyzers`, `expected_status`
     (or `expect_no_findings: true` for a negative control). `names` is a text that the
     first cause must have, and `never_names` lists texts that must not show up, such as a
     commit that is not to blame.
4. `kubetective benchmark` must pass. Only scenarios marked as advisory may fail.

Weight discipline: evidence weights follow the shared scale in
`internal/score` (mechanism ≈20–30, temporal ≈25–30, corroboration ≈10–15).
Scores are calibrated against the suite; if your scenario changes calibration,
`benchmark` reports the new leave-one-out validation - keep it green.

## Code style

- `gofmt` clean, `go vet` clean.
- Every exported symbol documented.
- Tests for everything; keep the "deterministic first" rule: no LLM in the
  engine path, no cluster mutation in the investigation path.

## Releasing

The full runbook is in [RELEASING.md](RELEASING.md). Short version:

```sh
make install-hooks              # once: pre-commit version gate
make release VERSION=vX.Y.Z     # after the CHANGELOG section is committed
```

## Security

Report vulnerabilities privately - see [`SECURITY.md`](SECURITY.md).

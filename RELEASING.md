# Releasing KubeTective

This is the full release runbook. One script does most of it. The rest is
listed here so nothing lives only in someone's head.

## What a release touches

| Where | What changes | Who changes it |
|---|---|---|
| `internal/engine/engine.go` | `Version`, the canonical version | `hack/bump-version.sh` |
| `Dockerfile` | ldflags version stamp | `hack/bump-version.sh` |
| `server.json` | MCP Registry version and image tag | `hack/bump-version.sh` (release versions only) |
| `site/index.html` | JSON-LD `softwareVersion`, .deb/.rpm file names | `hack/bump-version.sh` (release versions only) |
| `action.yml`, `docs/github-action.md` | CLI version the GitHub Action installs | `hack/bump-version.sh` (release versions only) |
| `CHANGELOG.md` | `## [X.Y.Z] - date` section | you, by hand, before the release |
| `reports/evaluation/latest.md` | evaluation report | you, with `make report` |
| `Formula/kubetective.rb` | tarball url and sha256 of the new tag | `hack/update-formula.sh` |
| [homebrew-kubetective](https://github.com/GlediLami/homebrew-kubetective) | copy of the formula | `hack/sync-tap.sh` |
| GitHub Release, ghcr.io image | binaries, deb/rpm, SBOMs, signatures | `.github/workflows/release.yml` on the tag push |
| [MCP Registry](https://registry.modelcontextprotocol.io) | `io.github.GlediLami/kubetective` entry | `mcp-publisher publish`, after the release workflow |
| Docs site | `site/` plus a generated `llms-full.txt` | `.github/workflows/pages.yml` on every push to main |

`hack/check-version.sh` checks that all the version sinks agree. It runs in CI,
in the release workflow and as a pre-commit hook (`make install-hooks`).

## Tools you need once

```sh
make install-hooks          # pre-commit version gate
brew install mcp-publisher  # MCP Registry CLI
gh auth status              # push rights to both repos
```

## Steps

1. Be on `main` with a clean tree and green CI.

2. Write the changelog. Move the notes under `## [Unreleased]` into a new
   `## [X.Y.Z] - YYYY-MM-DD` section. Refresh the evaluation report. Commit
   both.

   ```sh
   make build report
   git add CHANGELOG.md reports/evaluation/latest.md
   git commit -m "docs: changelog and evaluation report for X.Y.Z"
   ```

3. Preview, then cut the release.

   ```sh
   hack/release.sh vX.Y.Z --dry-run
   make release VERSION=vX.Y.Z
   ```

   The script stops if you are not on main, the tree is dirty or the
   changelog section is missing. Then it bumps every version sink, runs
   build, vet and tests, commits `chore: bump version to vX.Y.Z`, tags,
   pushes main and the tag, updates the formula sha from the tag tarball,
   commits `Formula: vX.Y.Z`, pushes, and syncs the tap repo.

4. Watch the release workflow. It reruns the gates, builds with goreleaser,
   signs with cosign (keyless) and then verifies the release from scratch.
   Signing tries four times, because the registry sometimes refuses an upload.
   If the run still fails there and the release does not exist yet, start the
   same run again: `gh run rerun <id> --failed`. The tag stays as it is.

   ```sh
   gh run watch $(gh run list --workflow=release --limit=1 --json databaseId -q '.[0].databaseId')
   ```

5. Publish the MCP Registry entry. This needs the new image on ghcr.io,
   because the registry checks its `io.modelcontextprotocol.server.name`
   label.

   ```sh
   mcp-publisher login github
   mcp-publisher publish
   ```

6. Check it as a user would.

   ```sh
   brew update && brew upgrade kubetective && kubetective version
   curl -s "https://registry.modelcontextprotocol.io/v0/servers?search=kubetective" | jq '.servers[].server.version'
   ```

7. Start the next cycle with a dev version. This leaves `server.json` and the
   site alone, because they describe the last release.

   ```sh
   make bump-version VERSION=vX.Y.(Z+1)-dev
   ```

## When the release workflow fails

The tag is already public, but nothing is published until goreleaser
succeeds. Fix the problem on main, then move the tag to the fixed commit and
push it again:

```sh
git tag -f vX.Y.Z <fixed-commit>
git push -f origin vX.Y.Z
```

Run `hack/update-formula.sh vX.Y.Z` and `hack/sync-tap.sh vX.Y.Z` again,
because the tarball sha changes with the tag. To rerun only the verify job
on an existing release:

```sh
gh workflow run release -f tag=vX.Y.Z
```

Failures we have hit before (v1.0.1):

- goreleaser's docker context has only the built binaries, so it needs
  `Dockerfile.release`, not the top-level `Dockerfile`.
- The formula can never pin the tag it ships in, because its sha comes from
  that tag's tarball. `check-version.sh` allows exactly this one-release gap
  when HEAD is the bump commit or carries the tag.
- The verify job must use goreleaser's real asset names and the image tag
  without the `v` prefix.

## The Homebrew tap

Users install with `brew install gledilami/kubetective/kubetective`. Homebrew
maps that to the repo `GlediLami/homebrew-kubetective`. The formula there is a
copy of `Formula/kubetective.rb` in this repo. Never edit the tap by hand.
Change the formula here and run `hack/sync-tap.sh <tag>`.

The formula builds from the source tarball with Go. It does not use the
goreleaser binaries.

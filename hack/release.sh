#!/usr/bin/env bash
# Cut a release end-to-end: bump the version everywhere, verify, build +
# test, commit, tag, push main + tag, refresh the brew formula sha, and
# sync the Homebrew tap repo. One command:
#
#   hack/release.sh v0.9.0             (or: make release VERSION=v0.9.0)
#   hack/release.sh v0.9.0 --dry-run    (print every step, change nothing)
#
# The GitHub Release itself is published by .github/workflows/release.yml,
# which fires on the tag push below: goreleaser builds the artifacts, cosign
# signs them keylessly, and a verify job re-checks the result.
set -euo pipefail

TAG="${1:?usage: hack/release.sh <version> [--dry-run]}"
DRY=0
[ "${2:-}" = "--dry-run" ] && DRY=1

run() {
  printf '  %s\n' "$*"
  if [ "$DRY" = 1 ]; then return 0; fi
  "$@"
}

cd "$(git rev-parse --show-toplevel)"

echo "== preflight"
if [ "$(git rev-parse --abbrev-ref HEAD)" != "main" ]; then
  echo "release: run from main (on $(git rev-parse --abbrev-ref HEAD))" >&2
  exit 1
fi
if [ -n "$(git status --porcelain)" ]; then
  echo "release: working tree is not clean" >&2
  exit 1
fi
# The changelog section is written by hand before releasing: move the
# [Unreleased] notes under "## [X.Y.Z] - YYYY-MM-DD" and commit that first.
if ! grep -q "^## \[${TAG#v}\]" CHANGELOG.md; then
  echo "release: CHANGELOG.md has no '## [${TAG#v}]' section yet" >&2
  exit 1
fi
echo "  on main, clean tree, changelog section present"

echo "== version"
if [ "$DRY" = 1 ]; then
  echo "  [dry-run] would bump version sinks to ${TAG}"
  ./hack/check-version.sh
else
  ./hack/bump-version.sh "$TAG"
fi

echo "== verify"
go build ./...
go vet ./...
go test ./...

echo "== commit the bump"
if [ "$DRY" = 1 ]; then
  echo "  [dry-run] would commit 'chore: bump version to ${TAG}'"
elif [ -n "$(git status --porcelain internal/engine/engine.go Dockerfile server.json site/index.html SECURITY.md action.yml docs/github-action.md)" ]; then
  git add internal/engine/engine.go Dockerfile server.json site/index.html SECURITY.md action.yml docs/github-action.md deploy/scheduled-scan.yaml
  git commit -m "chore: bump version to ${TAG}"
fi

echo "== tag + push"
run git tag "$TAG"
run git push origin main
run git push origin "$TAG"

echo "== brew formula (fetches the tag tarball sha)"
if [ "$DRY" = 1 ]; then
  echo "  [dry-run] formula url would become refs/tags/${TAG}.tar.gz + new sha"
else
  ./hack/update-formula.sh "$TAG"
  git add Formula/kubetective.rb
  git commit -m "Formula: ${TAG}"
  git push origin main
fi

echo "== homebrew tap sync"
if [ "$DRY" = 1 ]; then
  echo "  [dry-run] would sync ${TAG} to the tap repo"
else
  ./hack/sync-tap.sh "$TAG"
fi

echo
if [ "$DRY" = 1 ]; then echo "dry run of ${TAG} done, nothing changed."; exit 0; fi
echo "release ${TAG} done."
echo "the release workflow is now publishing ${TAG}: watch it with"
echo "  gh run watch \$(gh run list --workflow=release --limit=1 --json databaseId -q '.[0].databaseId')"
echo "when it is green, publish the MCP Registry entry (needs the new image):"
echo "  mcp-publisher login github && mcp-publisher publish"
echo "then start the next cycle: make bump-version VERSION=<next>-dev"
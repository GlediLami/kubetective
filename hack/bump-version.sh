#!/usr/bin/env bash
# Bump the canonical version across every version sink and prove consistency.
#
#   hack/bump-version.sh v0.10.0        # release version
#   hack/bump-version.sh v0.10.0-dev    # inter-release dev version
#
# Updates:
#   internal/engine/engine.go   canonical Version var
#   Dockerfile                  ldflags stamp
#   server.json                 MCP Registry entry (release versions only)
#   site/index.html             JSON-LD softwareVersion, .deb/.rpm names and the
#                               "verify a release" commands (release versions only)
#   action.yml, docs/github-action.md  the CLI version the action installs
#                               (release versions only)
#   deploy/scheduled-scan.yaml  image tag (release versions only)
#   SECURITY.md                 VERSION= in the verify steps (release versions only)
#
# A -dev version leaves server.json and the site alone: they describe what
# users can install, which is the last release.
# The brew formula is NOT touched here: it pins the latest git TAG, so it
# only moves when hack/release.sh (or hack/update-formula.sh) runs.
set -euo pipefail

V="${1:?usage: hack/bump-version.sh <version>}"
if ! [[ "$V" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  echo "invalid version '${V}' - expected vX.Y.Z or vX.Y.Z-<label>" >&2
  exit 1
fi

cd "$(git rev-parse --show-toplevel)"

# Version sits in a `var (...)` block, so the pattern must tolerate leading
# indentation and an absent `var` keyword. \{0,1\} is a POSIX BRE interval and
# works under both GNU and BSD sed.
sed -i.bak "s|^\([ 	]*\)\(var \)\{0,1\}Version\([ 	]*\)=[ 	]*\".*\"|\1\2Version\3= \"${V}\"|" internal/engine/engine.go
sed -i.bak "s|engine.Version=[^\"]*|engine.Version=${V}|" Dockerfile
rm -f internal/engine/engine.go.bak Dockerfile.bak

if [[ "$V" != *-* ]]; then
  N="${V#v}"
  sed -i.bak -E "s|\"version\": \"[^\"]*\"|\"version\": \"${N}\"|; s|(ghcr.io/gledilami/kubetective:)[^\"]*|\1${N}|" server.json
  sed -i.bak -E "s|\"softwareVersion\": \"[^\"]*\"|\"softwareVersion\": \"${N}\"|; s#kubetective_[0-9][0-9.]*_(linux|checksums)#kubetective_${N}_\1#g; s|VERSION=v[0-9][0-9.]*|VERSION=v${N}|" site/index.html
  sed -i.bak -E "s|^VERSION=v[0-9][0-9.]*|VERSION=v${N}|" SECURITY.md
  sed -i.bak -E "s|^(    default: )v[0-9][0-9.]*$|\1v${N}|" action.yml
  sed -i.bak -E "s#(GlediLami/kubetective@)v[0-9][0-9.]*#\1v${N}#; s#^(\| \`version\` \| \`)v[0-9][0-9.]*#\1v${N}#" docs/github-action.md
  sed -i.bak -E "s|(ghcr.io/gledilami/kubetective:)[0-9][0-9.]*|\1${N}|" deploy/scheduled-scan.yaml
  rm -f deploy/scheduled-scan.yaml.bak
  rm -f action.yml.bak docs/github-action.md.bak
  rm -f server.json.bak site/index.html.bak SECURITY.md.bak
fi

# A no-op sed is the failure mode that matters here: it leaves the canonical
# version untouched and every other sink bumped. Fail loudly instead.
STAMPED="$(awk -F'"' \
  '/^[[:space:]]*(var[[:space:]]+)?Version[[:space:]]*=[[:space:]]*"/ {print $2; exit}' \
  internal/engine/engine.go)"
if [ "$STAMPED" != "$V" ]; then
  echo "bump-version: engine.go still reads '${STAMPED:-<unreadable>}' after the rewrite" >&2
  exit 1
fi

./hack/check-version.sh
echo "version bumped to ${V}"
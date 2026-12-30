#!/usr/bin/env bash
# Print hack/krew/kubetective.yaml with the version, URLs and sha256 values of
# one release. The sums come from the checksums file of that release, so
# nothing is typed by hand. Comments are dropped, krew-index does not need them.
#
#   gh release download v1.1.0 -R GlediLami/kubetective -p '*_checksums.txt'
#   hack/krew/fill-sha256.sh v1.1.0 kubetective_1.1.0_checksums.txt > kubetective.yaml
set -euo pipefail

TAG="${1:?usage: fill-sha256.sh <tag> <checksums-file>}"
SUMS="${2:?usage: fill-sha256.sh <tag> <checksums-file>}"
[[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "not a release tag: $TAG" >&2; exit 1; }
VERSION="${TAG#v}"
MANIFEST="$(cd "$(dirname "$0")" && pwd)/kubetective.yaml"

out="$(grep -v '^#' "$MANIFEST" | sed -E \
  -e "s|^  version: .*|  version: ${TAG}|" \
  -e "s|/download/v[0-9.]+/kubetective_[0-9.]+_|/download/${TAG}/kubetective_${VERSION}_|")"

for platform in darwin_amd64 darwin_arm64 linux_amd64 linux_arm64 windows_amd64 windows_arm64; do
  ext=tar.gz
  [[ "$platform" == windows_* ]] && ext=zip
  file="kubetective_${VERSION}_${platform}.${ext}"
  sum="$(awk -v f="$file" '$2 == f {print $1}' "$SUMS")"
  [[ "$sum" =~ ^[0-9a-f]{64}$ ]] || { echo "no sha256 for ${file} in ${SUMS}" >&2; exit 1; }
  out="${out//REPLACE_WITH_SHA256_${platform}/$sum}"
done

if grep -q REPLACE_WITH <<< "$out"; then
  echo "a placeholder is left in the manifest" >&2
  exit 1
fi
printf '%s\n' "$out"

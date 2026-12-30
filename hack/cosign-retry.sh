#!/usr/bin/env bash
# Run cosign, and try again when it fails.
#
# Signing is the last step of a release, after about seven minutes of building,
# and it talks to Fulcio, Rekor and ghcr.io. The release of v1.7.0 failed there
# with MANIFEST_BLOB_UNKNOWN, an error of the registry that was gone later.
# A second signature of the same digest does no harm.
set -uo pipefail

tries=${COSIGN_TRIES:-4}
pause=${COSIGN_PAUSE:-10}
for ((i = 1; ; i++)); do
  cosign "$@" && exit 0
  code=$?
  if ((i >= tries)); then
    echo "cosign failed $i times, giving up" >&2
    exit "$code"
  fi
  echo "cosign failed with exit code $code, try $((i + 1)) of $tries in $((pause * i)) s" >&2
  sleep $((pause * i))
done

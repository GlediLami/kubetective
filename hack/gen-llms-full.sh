#!/usr/bin/env bash
# Build llms-full.txt: every user-facing doc in one plain-text file, so an
# AI assistant can read the whole project in one fetch. The pages workflow
# runs this before publishing site/, so the file is never stale and is not
# committed.
#
#   hack/gen-llms-full.sh [out]     (default: site/llms-full.txt)
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
OUT="${1:-site/llms-full.txt}"

SOURCES=(
  site/llms.txt
  README.md
  docs/cli.md
  docs/configuration.md
  docs/architecture.md
  docs/comparison.md
  docs/api.md
  docs/alerts.md
  docs/github-action.md
  docs/articles/oomkill-to-commit.md
  skills/kubernetes-incident-investigation/SKILL.md
  scenarios/README.md
  SECURITY.md
)

{
  echo "# KubeTective: full documentation"
  echo
  echo "Source: https://github.com/GlediLami/kubetective"
  echo "Docs: https://gledilami.github.io/kubetective/"
  echo "Generated from commit $(git rev-parse --short HEAD)."
  for f in "${SOURCES[@]}"; do
    echo
    echo "---"
    echo
    echo "File: https://github.com/GlediLami/kubetective/blob/main/${f}"
    echo
    cat "$f"
  done
} > "$OUT"

echo "wrote ${OUT} ($(wc -c < "$OUT") bytes from ${#SOURCES[@]} files)"

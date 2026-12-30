#!/usr/bin/env bash
# The second blind test of v1.7: 14 incidents, answers written down first (answers.md).
#
#   run.sh setup             # controllers and CRDs, once per cluster
#   run.sh list              # groups and incidents
#   run.sh up <what>...      # build incidents, wait until they show, print the commands
#   run.sh record <dir> <what>...   # run the printed commands and keep the output
#   run.sh down <what>...    # remove them again
#
# <what> is a group (a or b) or a number (01 to 14). The order: up a, record out a,
# down a, then the same for b. Group b breaks the whole cluster until "down".
#
# KUBECONFIG must be set to a file of its own, and its context must be a kind
# cluster with one node. KT is the kubetective binary.
set -euo pipefail
KT="${KT:-kubetective}"
HERE="$(cd "$(dirname "$0")" && pwd)"

members() {
  case "$1" in
  # 08 and 13 have to be fresh, so they are recorded first.
  a) echo 08 13 01 02 03 04 05 07 09 10 11 12 14 ;;
  b) echo 06 ;;
  *)
    if [[ "$1" != [0-9][0-9] || ! -f "$HERE/$1.sh" ]]; then
      echo "unknown group or incident: $1" >&2
      return 1
    fi
    echo "$1"
    ;;
  esac
}

guard() {
  : "${KUBECONFIG:?set KUBECONFIG to the file of the throwaway kind cluster}"
  local ctx
  ctx="$(kubectl config current-context)"
  case "$ctx" in kind-*) ;; *) echo "context $ctx is not a kind cluster" >&2; exit 1 ;; esac
  [ "$(kubectl get nodes --no-headers | wc -l)" = 1 ] || { echo "this set needs exactly one node" >&2; exit 1; }
}

# Helpers for the incident files.
now() { date -u +%FT%TZ; }
node() { kubectl get nodes -o jsonpath='{.items[0].metadata.name}'; }
roll() { kubectl -n "$1" rollout status "$2" --timeout="${3:-180s}" >/dev/null; }
release() { kubectl -n "$1" set env "$2" RELEASE="${3:-2026.52}" >/dev/null; }
status() { kubectl -n "$1" patch "$2" "$3" --subresource=status --type=merge -p "{\"status\":$4}" >/dev/null; }
event() { kubectl -n "$1" get events -o jsonpath='{range .items[*]}{.message}{"\n"}{end}' | grep -F -- "$2" >/dev/null; }
logs() { kubectl -n "$1" logs "$2" --tail=50 2>/dev/null | grep -F -- "$3" >/dev/null; }
waiting() { kubectl -n "$1" get pods -l "app=$2" -o jsonpath='{.items[*].status.containerStatuses[*].state.waiting.reason}' | grep -F -- "$3" >/dev/null; }
no_ready_pod() { [ "$(kubectl -n "$1" get deployment "$2" -o jsonpath='{.status.readyReplicas}')" = "" ]; }
ready_is() { [ "$(kubectl -n "$1" get "$2" "$3" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" = "$4" ]; }
until_ok() {
  local end=$((SECONDS + $1)); shift
  until "$@"; do [ "$SECONDS" -lt "$end" ] || return 1; sleep 3; done
}

# Every incident runs in a subshell. Its file sets CMD and overrides these.
load() {
  CMD="" SOAK=0 LIMIT=240
  before() { :; }; change() { :; }; shown() { :; }; late() { :; }; late_shown() { :; }; clean() { :; }
  # shellcheck source=/dev/null
  . "$HERE/$1.sh"
}

build() {
  load "$1"
  before
  kubectl apply -f "$HERE/$1.yaml" >/dev/null
  change
}

each() {
  [ "$#" -gt 0 ] || { echo "say which group or incident" >&2; return 1; }
  local w
  for w in "$@"; do members "$w" || return 1; done | tr ' ' '\n'
}

case "${1:-}" in
setup)
  guard
  flux install --components=source-controller,helm-controller >/dev/null
  kubectl apply -f "$HERE/crds.yaml" >/dev/null
  kubectl wait --for=condition=Established crd --all --timeout=60s >/dev/null
  echo "ready"
  ;;
list)
  for g in a b; do echo "$g: $(members "$g")"; done
  ;;
build) guard; build "$2" ;; # used by up
up)
  guard; shift
  ids="$(each "$@")"
  failed=""
  for id in $ids; do
    echo "$id: building" >&2
    # A process of its own, because "||" switches set -e off in a subshell.
    "$0" build "$id" || { echo "$id: could not be built" >&2; failed="$failed $id"; }
  done
  built=$SECONDS soak=0
  for id in $ids; do
    (load "$id"; until_ok "$LIMIT" shown) || { echo "$id: does NOT show, do not grade it" >&2; failed="$failed $id"; }
    s="$(load "$id"; echo "$SOAK")"
    [ "$s" -le "$soak" ] || soak=$s
  done
  left=$((built + soak - SECONDS))
  if [ "$left" -gt 0 ]; then echo "waiting ${left}s, some of them only count when they are older" >&2; sleep "$left"; fi
  # The last changes come after the wait, for what must be young when it is judged.
  for id in $ids; do (load "$id"; late); done
  for id in $ids; do
    (load "$id"; until_ok 90 late_shown) || { echo "$id: does NOT show, do not grade it" >&2; failed="$failed $id"; }
  done
  echo "Run these now, within 5 minutes:"
  for id in $ids; do (load "$id"; echo "$id  $KT $CMD"); done
  [ -z "$failed" ] || { echo "not usable:$failed" >&2; exit 1; }
  ;;
record)
  guard
  out="${2:?usage: run.sh record <dir> <what>...}"; shift 2
  ids="$(each "$@")"
  for id in $ids; do
    mkdir -p "$out/$id"
    # shellcheck disable=SC2086
    (load "$id"; KUBETECTIVE_HOME="$out/$id" "$KT" $CMD >"$out/$id/report.txt" 2>&1) || true
    echo "$id  $out/$id/report.txt"
  done
  ;;
down)
  guard; shift
  ids="$(each "$@")"
  for id in $ids; do
    echo "$id: removing" >&2
    (load "$id"; clean) || echo "$id: cleanup was not complete" >&2
    kubectl delete --ignore-not-found --timeout=180s -f "$HERE/$id.yaml" >/dev/null || echo "$id: something is left" >&2 &
  done
  wait
  ;;
*) sed -n 2,14p "$0"; exit 1 ;;
esac

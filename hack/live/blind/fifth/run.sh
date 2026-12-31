#!/usr/bin/env bash
# The blind test of v1.8: 18 incidents, answers written down first (answers.md).
#
#   kind create cluster --name kt-blind5 --config kind.yaml
#   run.sh setup             # the CRD, once per cluster
#   run.sh list              # groups and incidents
#   run.sh up <what>...      # build incidents, wait until they show, print the commands
#   run.sh record <dir> <what>...   # run the printed commands once and keep the output
#   run.sh down <what>...    # remove them again
#
# <what> is a group (a, b or c) or a number (01 to 18). The order: up a, record out a,
# down a, then the same for b and c. b looks at the whole cluster, and c breaks a node.
#
# KUBECONFIG must be set to a file of its own, and its context must be a kind
# cluster made from kind.yaml. KT is the binary under test. With KT_OLD, record
# also runs an older one at the same moment for 01 to 12.
set -euo pipefail
KT="${KT:-kubetective}"
KT_OLD="${KT_OLD:-}"
HERE="$(cd "$(dirname "$0")" && pwd)"
C="$(kubectl config current-context 2>/dev/null || true)"
C="${C#kind-}"
STATE="${STATE:-$(mktemp -d)}"
export STATE

members() {
  case "$1" in
  # 02 has to be fresh, so it is recorded first.
  a) echo 02 01 03 04 05 06 07 08 09 10 11 12 13 15 17 18 ;;
  b) echo 16 ;;
  c) echo 14 ;;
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
  [ "$(kubectl get nodes --no-headers | wc -l)" = 5 ] || { echo "this set needs the 5 nodes of kind.yaml" >&2; exit 1; }
}

# Helpers for the incident files.
roll() { kubectl -n "$1" rollout status "$2" --timeout="${3:-180s}" >/dev/null; }
release() { kubectl -n "$1" set env "$2" RELEASE="${3:-2026.52}" >/dev/null; }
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

run_one() {
  load "$3"
  # shellcheck disable=SC2086
  { echo "\$ kubetective $CMD"; KUBETECTIVE_HOME="$(mktemp -d)" "$1" $CMD 2>&1 || echo "(exit code $?)"; } >"$2"
}

case "${1:-}" in
setup)
  guard
  kubectl apply -f "$HERE/crds.yaml" >/dev/null
  kubectl wait --for=condition=Established crd --all --timeout=60s >/dev/null
  echo "ready"
  ;;
list)
  for g in a b c; do echo "$g: $(members "$g")"; done
  ;;
build) guard; build "$2" ;; # used by up
up)
  guard; shift
  ids="$(each "$@")"
  failed=""
  for id in $ids; do
    # A process of its own, because "||" switches set -e off in a subshell.
    { "$0" build "$id" || echo "$id: could not be built" >&2; } &
  done
  wait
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
  mkdir -p "$out/b180" "$out/b170"
  for id in $ids; do
    run_one "$KT" "$out/b180/$id.txt" "$id" &
    if [ -n "$KT_OLD" ] && [ "$id" -le 12 ]; then run_one "$KT_OLD" "$out/b170/$id.txt" "$id" & fi
    wait
    echo "$id recorded"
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
*) sed -n 2,16p "$0"; exit 1 ;;
esac

#!/usr/bin/env bash
# The blind test of v1.7: 24 incidents, answers written down first (answers.md).
#
#   run.sh setup             # controllers and CRDs, once per cluster
#   run.sh list              # groups and incidents
#   run.sh up <what>...      # build incidents, wait until they show, print the commands
#   run.sh record <dir> <what>...   # run the printed commands and keep the output
#   run.sh down <what>...    # remove them again
#
# <what> is a group (a to g) or a number (01 to 24). The order: a, then b and d
# together ("up b d"), c, e, f, g. Each time up, record, down. Groups e, f and g
# break the whole cluster until "down".
#
# KUBECONFIG must be set to a file of its own, and its context must be a kind
# cluster with one node. KT is the kubetective binary.
set -euo pipefail
KT="${KT:-kubetective}"
HERE="$(cd "$(dirname "$0")" && pwd)"
CERT_MANAGER=v1.22.0
ARGO_CD=v3.6.7

members() {
  case "$1" in
  a) echo 01 03 07 09 13 14 17 19 ;;
  b) echo 02 04 05 10 15 20 ;;
  c) echo 06 12 16 21 22 ;;
  d) echo 08 18 ;;
  e) echo 11 ;;
  f) echo 23 ;;
  g) echo 24 ;;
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
ago() { date -u -d "-$1 min" +%FT%TZ; }
render() { sed -e "s/@NOW@/$(ago 0)/g" -e "s/@AGO1M@/$(ago 1)/g" -e "s/@AGO3M@/$(ago 3)/g" -e "s/@AGO2D@/$(ago 2880)/g" "$1"; }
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
  before() { :; }; change() { :; }; shown() { :; }; late() { :; }; clean() { :; }
  # shellcheck source=/dev/null
  . "$HERE/$1.sh"
}

build() {
  load "$1"
  before
  render "$HERE/$1.yaml" | kubectl apply -f - >/dev/null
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
  flux install --components=source-controller,kustomize-controller,helm-controller >/dev/null
  kubectl apply -f "https://github.com/cert-manager/cert-manager/releases/download/$CERT_MANAGER/cert-manager.yaml" >/dev/null
  # Only the CRD: the Applications of this set carry their status in the manifest.
  kubectl apply --server-side -f "https://raw.githubusercontent.com/argoproj/argo-cd/$ARGO_CD/manifests/crds/application-crd.yaml" >/dev/null
  kubectl apply -f "$HERE/crds.yaml" >/dev/null
  kubectl wait --for=condition=Established crd --all --timeout=60s >/dev/null
  for d in cert-manager cert-manager-cainjector cert-manager-webhook; do roll cert-manager "deployment/$d" 300s; done
  echo "ready"
  ;;
list)
  for g in a b c d e f g; do echo "$g: $(members "$g")"; done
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
  for id in $ids; do (load "$id"; late); done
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
    render "$HERE/$id.yaml" | kubectl delete --ignore-not-found --timeout=180s -f - >/dev/null || echo "$id: something is left" >&2
  done
  ;;
*) sed -n 2,17p "$0"; exit 1 ;;
esac

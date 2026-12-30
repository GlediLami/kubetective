#!/usr/bin/env bash
# Break things in a real cluster and record what the engine sees.
#
#   hack/live/incidents.sh apply            # create the workloads (first half)
#   hack/live/incidents.sh change           # break the ones that worked before
#   hack/live/incidents.sh record <out-dir> # investigate each one, keep the record
#
# The cluster is whatever KUBECONFIG points at. Use a throwaway one: this creates
# about 25 namespaces, and one incident stops a node. Set KT to the kubetective
# binary and DOCKER to the docker command that runs the kind node.
#
# The faults are injected, and the applications are small. Everything the engine
# reads (states, events, exit codes, timing) comes from a real API server, a real
# kubelet and a real container runtime.
set -euo pipefail
KT="${KT:-kubetective}"
DOCKER="${DOCKER:-docker}"
HERE="$(cd "$(dirname "$0")" && pwd)"
GATEWAY_API=v1.7.1
CERT_MANAGER=v1.22.0
REPO="${REPO:-/tmp/kt-live-manifests}" # Git history for the incidents that follow a commit

# name | namespace | target | since
INCIDENTS="
migration-job-no-db|billing|job/migrate
cronjob-bad-flag|reports|cronjob/nightly
over-quota|sandbox|deployment/web
image-tag-typo|catalog|deployment/catalog
readonly-rootfs|media|deployment/thumbs
root-not-allowed|payments|deployment/payments
slow-start-liveness|search|deployment/search
readiness-wrong-port|cart|deployment/cart
service-label-typo|profile|service/profile
service-port-name|orders|service/orders
configmap-key-missing|mail|deployment/mailer
no-storage-class|warehouse|statefulset/db
node-selector-nowhere|ml|deployment/trainer
pod-finalizer|legacy|pod/worker
lb-pending|edge|service/edge
crash-missing-env|auth|deployment/auth
backend-down|storefront|deployment/storefront
db-in-configmap|inventory|deployment/inventory
netpol-blocks-db|ledger|deployment/ledger
ingress-wrong-service|blog|service/blog
commit-lowers-memory|checkout|deployment/checkout
commit-unrelated|shipping|deployment/shipping
egress-policy-no-dns|tickets|deployment/tickets
gateway-route-no-service|web|httproute/web
certificate-no-issuer|portal|ingress/portal
"

each() {
  local name ns target
  while IFS='|' read -r name ns target; do
    if [ -n "$name" ]; then "$1" "$name" "$ns" "$target"; fi
  done <<<"$INCIDENTS"
}
mkns() { kubectl create namespace "$2" --dry-run=client -o yaml | kubectl apply -f - >/dev/null; }

commit() { # message, author date is now
  git -C "$REPO" add -A
  git -C "$REPO" -c user.name="Platform Team" -c user.email=platform@example.com commit -qm "$1"
}

record() {
  local out="$OUT/$1"
  mkdir -p "$out"
  local extra=()
  case "$1" in commit-*) extra=(--git-repo "$REPO") ;; esac
  KUBETECTIVE_HOME="$out" "$KT" investigate "$3" -n "$2" --since=30m --details "${extra[@]}" >"$out/report.txt" 2>&1 || true
  printf '%-24s %s\n' "$1" "$(grep -A1 '^ROOT CAUSE' "$out/report.txt" | tail -1 | cut -c1-150)"
}

case "${1:-}" in
apply)
  each mkns
  mkns - agents
  # Only the types. No gateway controller runs, as in a cluster where somebody
  # installed the CRDs and forgot the rest.
  kubectl apply --server-side -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/$GATEWAY_API/standard-install.yaml" >/dev/null
  kubectl apply -f "https://github.com/cert-manager/cert-manager/releases/download/$CERT_MANAGER/cert-manager.yaml" >/dev/null
  kubectl -n cert-manager wait --for=condition=Available deployment --all --timeout=180s >/dev/null
  # The webhook accepts requests a moment after its pod is ready.
  for _ in $(seq 20); do
    if kubectl apply -f "$HERE/incidents.yaml" >/dev/null; then break; fi
    sleep 3
  done
  mkdir -p "$REPO"
  git -C "$REPO" init -q
  cp "$HERE/repo-before/"*.yaml "$REPO/"
  commit "checkout and shipping: initial manifests"
  kubectl apply -f "$REPO" >/dev/null
  kubectl -n legacy wait --for=condition=Ready pod/worker --timeout=120s >/dev/null
  kubectl -n legacy delete pod worker --wait=false >/dev/null
  ;;
change)
  kubectl -n checkout rollout status deployment/checkout --timeout=120s
  kubectl -n shipping rollout status deployment/shipping --timeout=120s
  cp "$HERE/repo-after/checkout.yaml" "$REPO/checkout.yaml"
  commit "checkout: smaller footprint"
  kubectl apply -f "$REPO/checkout.yaml" >/dev/null
  # Shipping breaks because its queue goes away. The commit only adds a comment.
  cp "$HERE/repo-after/shipping.yaml" "$REPO/shipping.yaml"
  commit "shipping: document the owner"
  kubectl apply -f "$REPO/shipping.yaml" >/dev/null
  kubectl -n shipping scale deployment/queue --replicas=0 >/dev/null
  ;;
record)
  OUT="${2:?usage: incidents.sh record <out-dir>}"
  each record
  # Last, because a stopped node takes the other incidents down with it.
  node=$(kubectl -n agents get pod -l app=agent -o jsonpath='{.items[0].spec.nodeName}')
  "$DOCKER" stop "$node" >/dev/null
  kubectl wait --for=condition=Ready=Unknown "node/$node" --timeout=120s >/dev/null
  record node-stopped agents deployment/agent
  "$DOCKER" start "$node" >/dev/null
  ;;
*)
  sed -n 2,16p "$0"
  exit 1
  ;;
esac

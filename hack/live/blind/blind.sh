#!/usr/bin/env bash
# The blind test of v1.6: faults with answers written down first (answers.md).
#
#   blind.sh setup            # throwaway kind cluster with 3 nodes, see KUBECONFIG
#   blind.sh change           # break what worked before
#   blind.sh record <out-dir> # investigate each incident, 4 at a time
#
#   blind.sh second           # the second set, in the same cluster. Record it with
#                             # ANSWERS=second/answers.md
#
# KT is the kubetective binary, NODES the kind cluster name.
set -euo pipefail
KT="${KT:-kubetective}"
C="${NODES:-kt-blind}"
HERE="$(cd "$(dirname "$0")" && pwd)"
ANSWERS="${ANSWERS:-$HERE/answers.md}"
case "${1:-}" in
setup)
  # control-plane is the node to drain, worker has the GPU, worker2 runs the rest.
  kubectl taint node "$C-control-plane" node-role.kubernetes.io/control-plane:NoSchedule- >/dev/null || true
  kubectl label node "$C-control-plane" pool=drain --overwrite >/dev/null
  kubectl taint node "$C-worker" nvidia.com/gpu=present:NoSchedule --overwrite >/dev/null
  kubectl patch node "$C-worker" --subresource=status --type=json \
    -p '[{"op":"add","path":"/status/capacity/nvidia.com~1gpu","value":"1"}]' >/dev/null
  curl -sfL https://github.com/kubernetes-sigs/metrics-server/releases/download/v0.9.2/components.yaml |
    sed 's/- --kubelet-use-node-status-port/&\n        - --kubelet-insecure-tls/' | kubectl apply -f - >/dev/null
  kubectl create namespace gpu-jobs --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n gpu-jobs apply -f - >/dev/null <<'Y'
apiVersion: v1
kind: Pod
metadata: {name: nightly-finetune}
spec:
  tolerations: [{key: nvidia.com/gpu, operator: Exists}]
  containers: [{name: app, image: "busybox:1.36", command: [sleep, "36000"], resources: {limits: {nvidia.com/gpu: 1}}}]
Y
  kubectl -n gpu-jobs wait --for=condition=Ready pod/nightly-finetune --timeout=120s >/dev/null
  kubectl apply -f "$HERE/incidents.yaml" 2>&1 | grep -v created || true
  kubectl wait --for=condition=Established crd/databases.data.example.com --timeout=30s >/dev/null
  kubectl apply -f "$HERE/databases.yaml" >/dev/null
  kubectl -n b-dbs patch database billing-db --subresource=status --type=merge -p '{"status":{"conditions":[{"type":"Ready","status":"False","reason":"StorageQuotaExceeded","message":"cannot provision 500Gi: project quota is 200Gi","lastTransitionTime":"'"$(date -u +%FT%TZ)"'"}]}}' >/dev/null
  # A webhook whose Service has no pods.
  kubectl apply -f - >/dev/null <<'Y'
apiVersion: v1
kind: Service
metadata: {name: policy-hook, namespace: b-operators}
spec: {selector: {app: policy-hook}, ports: [{port: 443, targetPort: 8443}]}
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: pod-policy}
webhooks:
- name: pods.policy.example.com
  admissionReviewVersions: [v1]
  sideEffects: None
  failurePolicy: Fail
  timeoutSeconds: 5
  namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: b-webhook}}
  clientConfig: {service: {name: policy-hook, namespace: b-operators, path: /}}
  rules: [{apiGroups: [""], apiVersions: [v1], operations: [CREATE], resources: [pods]}]
Y
  kubectl -n b-webhook create deployment vault --image=busybox:1.36 -- sleep 36000 >/dev/null
  ;;
change)
  kubectl -n b-queue rollout status statefulset/queue --timeout=120s >/dev/null
  kubectl -n b-search rollout status deployment/search --timeout=60s >/dev/null
  kubectl -n b-ledger rollout status statefulset/ledger --timeout=60s >/dev/null
  cmd() { printf '{"spec":{"template":{"spec":{"containers":[{"name":"app","command":["sh","-c","%s"]}]}}}}' "$1"; }
  kubectl -n b-queue patch statefulset queue -p "$(cmd 'echo queue: unknown flag --max-depht >&2; exit 2')" >/dev/null
  kubectl -n b-ledger patch statefulset ledger -p '{"spec":{"updateStrategy":{"rollingUpdate":{"partition":2}}}}' >/dev/null
  kubectl -n b-ledger patch statefulset ledger -p "$(cmd 'echo v2; sleep 36000')" >/dev/null
  kubectl -n b-logs patch daemonset shipper -p "$(cmd 'echo v2; sleep 36000')" >/dev/null
  kubectl -n b-frontdoor rollout pause deployment/frontdoor >/dev/null
  kubectl -n b-frontdoor set env deployment/frontdoor RELEASE=v2 >/dev/null
  kubectl -n b-search patch deployment search --type=json -p '[{"op":"replace","path":"/spec/template/spec/containers/0/readinessProbe/httpGet/path","value":"/healthz"}]' >/dev/null
  kubectl delete namespace b-archive --wait=false >/dev/null
  # The drain hangs on the PodDisruptionBudget, so it is cut off.
  timeout 25 kubectl drain "$C-control-plane" --ignore-daemonsets --delete-emptydir-data \
    --pod-selector 'app in (session,reports)' >/dev/null 2>&1 || true
  ;;
second)
  python3 "$HERE/second/generate.py" | kubectl apply -f - 2>&1 | grep -v created || true
  sleep 3
  "$HERE/second/after.sh"
  ;;
record)
  OUT="${2:?usage: blind.sh record <out-dir>}"
  one() {
    IFS='|' read -r _ _ name target _ <<<"$1"
    name="$(echo "$name" | xargs)"; mkdir -p "$OUT/$name"
    # shellcheck disable=SC2086
    KUBETECTIVE_HOME="$OUT/$name" "$KT" investigate $target --since=60m --details >"$OUT/$name/report.txt" 2>&1 || true
  }
  while read -r l; do
    one "$l" &
    [ "$(jobs -r | wc -l)" -lt 4 ] || wait -n
  done < <(grep -E '^\| [0-9]+ ' "$ANSWERS")
  wait
  while IFS='|' read -r _ n name _ want _; do
    name="$(echo "$name" | xargs)"
    printf '%s %s\n   want: %s\n   got:  %s [%s]\n' "$n" "$name" "$want" \
      "$(grep -A1 -E '^(ROOT CAUSE|PROBABLE|MOST LIKELY)' "$OUT/$name/report.txt" | tail -1 | cut -c1-230)" \
      "$(grep -E 'Status|Confidence' "$OUT/$name/report.txt" | tr -d '│\n' | xargs)"
  done < <(grep -E '^\| [0-9]+ ' "$ANSWERS")
  ;;
*) sed -n 2,12p "$0"; exit 1 ;;
esac

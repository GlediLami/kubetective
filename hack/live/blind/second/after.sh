#!/usr/bin/env bash
# What cannot be applied together with the rest, or breaks what worked before.
set -euo pipefail
kubectl apply -f - >/dev/null <<'Y'
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: edge, namespace: c-tls}
spec: {secretName: edge-tls, dnsNames: [edge.example.com], issuerRef: {name: letsencrypt}}
---
apiVersion: cache.example.org/v1
kind: Redis
metadata: {name: redis, namespace: c-trap}
spec: {replicas: 3}
Y
now="$(date -u +%FT%TZ)"
kubectl -n c-tls patch certificate edge --subresource=status --type=merge -p '{"status":{"conditions":[{"type":"Issuing","status":"True","reason":"DoesNotExist"},{"type":"Ready","status":"False","reason":"DoesNotExist","message":"Issuing certificate as Secret does not exist, issuer letsencrypt not found","lastTransitionTime":"'"$now"'"}]}}' >/dev/null
kubectl -n c-trap patch redis redis --subresource=status --type=merge -p '{"status":{"conditions":[{"type":"Ready","status":"False","reason":"Scaling","message":"2 of 3 replicas","lastTransitionTime":"'"$now"'"}]}}' >/dev/null
kubectl -n c-pausedok rollout status deployment/front --timeout=60s >/dev/null
kubectl -n c-pausedok rollout pause deployment/front >/dev/null
kubectl -n c-quota rollout status deployment/portal --timeout=60s >/dev/null
kubectl -n c-quota set env deployment/portal RELEASE=v2 >/dev/null
kubectl -n c-surge rollout status deployment/orders-api --timeout=60s >/dev/null
kubectl -n c-surge patch deployment orders-api -p '{"spec":{"template":{"spec":{"containers":[{"name":"app","resources":{"requests":{"memory":"900Gi"}}}]}}}}' >/dev/null
kubectl -n c-policy create deployment ingestor --image=busybox:1.36 -- sleep 36000 >/dev/null

CMD="investigate deployment/checkout -n checkout --since=60m"
change() {
  roll checkout deployment/checkout
  kubectl apply -f - >/dev/null <<'Y'
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: baseline, namespace: checkout}
spec: {podSelector: {}, policyTypes: [Egress], egress: [{to: [{podSelector: {}}]}]}
Y
  release warehouse deployment/stock
}
shown() { no_ready_pod checkout checkout && logs checkout deployment/checkout "bad address"; }

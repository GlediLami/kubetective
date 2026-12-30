CMD="investigate deployment/quotes -n quotes --since=60m"
change() {
  roll quotes deployment/quotes
  kubectl apply -f - >/dev/null <<'Y'
apiVersion: v1
kind: LimitRange
metadata: {name: container-defaults, namespace: quotes}
spec: {limits: [{type: Container, default: {memory: 64Gi}, defaultRequest: {memory: 64Gi}}]}
Y
  release quotes deployment/quotes
}
shown() { event quotes "Insufficient memory"; }

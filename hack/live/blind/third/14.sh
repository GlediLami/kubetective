CMD="investigate deployment/resizer -n thumbs --since=60m"
change() {
  roll thumbs deployment/resizer
  kubectl apply -f - >/dev/null <<'Y'
apiVersion: v1
kind: LimitRange
metadata: {name: defaults, namespace: thumbs}
spec: {limits: [{type: Container, default: {memory: 32Mi}, defaultRequest: {memory: 16Mi}}]}
Y
  release thumbs deployment/resizer
}
shown() {
  kubectl -n thumbs get pods -l app=resizer -o jsonpath='{.items[*].status.containerStatuses[*].lastState.terminated.reason}' | grep OOMKilled >/dev/null
}

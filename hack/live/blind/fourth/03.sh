CMD="investigate deployment/payments -n payments --since=60m"
change() {
  roll payments deployment/payments
  kubectl -n payments patch deployment payments -p '{"spec":{"template":{"spec":{"containers":[{"name":"app","env":[{"name":"WEBHOOK_KEY","valueFrom":{"secretKeyRef":{"name":"payments","key":"WEBHOOK_KEY"}}}]}]}}}}' >/dev/null
}
shown() { waiting payments payments CreateContainerConfigError; }

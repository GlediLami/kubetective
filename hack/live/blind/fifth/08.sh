CMD="investigate deployment/collector -n edge-metrics --since=60m"
change() {
  roll edge-metrics deployment/metrics-store
  roll edge-metrics deployment/collector
  kubectl -n edge-metrics patch deployment collector -p '{"spec":{"template":{"spec":{"hostNetwork":true}}}}' >/dev/null
}
shown() { kubectl -n edge-metrics logs -l app=collector --tail=20 | grep "bad address" >/dev/null; }

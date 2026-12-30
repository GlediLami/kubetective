CMD="investigate deployment/catalog -n catalog --since=60m"
change() {
  roll catalog deployment/catalog
  roll catalog deployment/images
  kubectl -n catalog patch configmap catalog --type=merge -p '{"data":{"app.json":"{\"listen\": 8080, \"cacheTTL\": \"5m\", \"currency\": \"EUR\"}\n"}}' >/dev/null
  release catalog deployment/catalog
}
shown() { waiting catalog catalog CrashLoopBackOff; }

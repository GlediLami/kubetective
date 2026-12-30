CMD="scan -n newsletter"
change() {
  until_ok 300 ready_is newsletter helmrelease newsletter True
  roll newsletter deployment/newsletter-podinfo
}
late() {
  kubectl -n newsletter patch helmrelease newsletter --type=merge -p '{"spec":{"values":{"service":{"type":"loadbalancer"}}}}' >/dev/null
  release newsletter deployment/subscriptions
}
late_shown() { ready_is newsletter helmrelease newsletter False; }
clean() { kubectl -n newsletter delete helmrelease newsletter --ignore-not-found --timeout=120s >/dev/null; }

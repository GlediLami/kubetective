CMD="scan -n mail-gw"
# The renewal is due 2 minutes after the first issue, the expiry comes after 60.
SOAK=900
change() {
  until_ok 120 ready_is mail-gw certificate mail-gw True
  roll mail-gw deployment/mail-gw
  kubectl delete clusterissuer internal >/dev/null
}
shown() {
  local due
  due="$(kubectl -n mail-gw get certificate mail-gw -o jsonpath='{.status.renewalTime}')"
  [ -n "$due" ] && [[ "$due" < "$(ago 0)" ]] && ready_is mail-gw certificate mail-gw True
}
clean() { kubectl delete clusterissuer internal --ignore-not-found >/dev/null; }

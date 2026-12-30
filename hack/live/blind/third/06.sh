CMD="scan -n storefront"
LIMIT=420
change() {
  until_ok 300 ready_is storefront helmrelease storefront True
  roll storefront deployment/banner
  kubectl -n storefront patch helmrelease storefront --type=merge -p '{"spec":{"values":{"image":{"tag":"6.16.90"},"ui":{"message":"Winter sale"}}}}' >/dev/null
  release storefront deployment/banner
}
shown() {
  ready_is storefront helmrelease storefront False &&
    [ "$(kubectl -n storefront get helmrelease storefront -o jsonpath='{.status.conditions[?(@.type=="Remediated")].status}')" = True ] &&
    roll storefront deployment/storefront-podinfo 5s
}
clean() { kubectl -n storefront delete helmrelease storefront --ignore-not-found --timeout=120s >/dev/null; }

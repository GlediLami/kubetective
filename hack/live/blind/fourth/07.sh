CMD="investigate deployment/coupons -n coupons --since=60m"
change() {
  roll coupons deployment/coupons
  kubectl -n coupons patch deployment coupons -p '{"spec":{"template":{"spec":{"imagePullSecrets":[{"name":"regcred"}],"containers":[{"name":"app","image":"ghcr.io/acme-example-internal/coupons:2.4.1"}]}}}}' >/dev/null
}
shown() { waiting coupons coupons ImagePullBackOff; }

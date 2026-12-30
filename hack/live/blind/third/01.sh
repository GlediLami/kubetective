CMD="investigate deployment/kiosk -n kiosk --since=60m"
change() {
  roll kiosk deployment/kiosk
  kubectl label namespace kiosk pod-security.kubernetes.io/enforce=restricted >/dev/null
  release kiosk deployment/kiosk
}
shown() { event kiosk "violates PodSecurity"; }

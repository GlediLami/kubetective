CMD="investigate deployment/tax-api -n tax --since=60m"
change() {
  roll tax deployment/tax-api
  kubectl -n tax set image deployment/tax-api app=busybox:1.36.77 >/dev/null
  until_ok 120 waiting tax tax-api ImagePullBackOff
  kubectl -n tax rollout undo deployment/tax-api >/dev/null
}
shown() { roll tax deployment/tax-api 5s && event tax "Back-off pulling image"; }

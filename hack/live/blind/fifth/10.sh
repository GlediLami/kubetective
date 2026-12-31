CMD="investigate deployment/media -n media --since=60m"
change() {
  roll media deployment/media
  kubectl -n media patch deployment media -p '{"spec":{"template":{"spec":{"nodeSelector":{"pool":"storage"}}}}}' >/dev/null
}
shown() { kubectl -n media get pods -l app=media --no-headers | grep Pending >/dev/null && event media "didn't match PersistentVolume's node affinity"; }

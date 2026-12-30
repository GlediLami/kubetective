CMD="investigate statefulset/docstore -n documents --since=60m"
SOAK=180
before() {
  kubectl -n local-path-storage scale deployment local-path-provisioner --replicas=0 >/dev/null
  kubectl -n local-path-storage wait --for=delete pod -l app=local-path-provisioner --timeout=60s >/dev/null
}
change() { roll documents deployment/viewer; release documents deployment/viewer; }
shown() { event documents "external provisioner"; }
clean() {
  kubectl -n local-path-storage scale deployment local-path-provisioner --replicas=1 >/dev/null
  roll local-path-storage deployment/local-path-provisioner
}

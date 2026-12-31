CMD="investigate node/$C-worker4 --since=60m"
SOAK=240
change() {
  roll telemetry deployment/gatherer
  docker exec "$C-worker4" systemctl stop containerd
}
shown() { [ "$(kubectl get node "$C-worker4" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}')" != True ]; }
clean() { docker exec "$C-worker4" systemctl start containerd; }

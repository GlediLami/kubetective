CMD="investigate deployment/tickets -n tickets --since=60m"
SOAK=60
node() { kubectl get nodes -o jsonpath='{.items[0].metadata.name}'; }
node_ready() { [ "$(kubectl get nodes -o jsonpath='{.items[0].status.conditions[?(@.type=="Ready")].status}')" = "$1" ]; }
change() {
  roll tickets deployment/tickets
  docker exec "$(node)" systemctl stop kubelet
  until_ok 180 node_ready Unknown
  release tickets deployment/tickets
}
shown() { node_ready Unknown && kubectl -n tickets get pods -l app=tickets --no-headers | grep Pending >/dev/null; }
clean() { docker exec "$(node)" systemctl start kubelet; until_ok 180 node_ready True; }

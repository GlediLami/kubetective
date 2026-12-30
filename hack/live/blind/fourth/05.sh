CMD="investigate job/statements-2026-12 -n statements --since=60m"
SOAK=360
shown() {
  kubectl -n statements get pods -l job-name=statements-2026-12 -o jsonpath='{.items[*].status.containerStatuses[?(@.name=="statements")].state.terminated.reason}' | grep Completed >/dev/null
}

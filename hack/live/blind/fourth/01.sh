CMD="investigate cronjob/accounts-backup -n accounts --since=60m"
shown() {
  kubectl -n accounts get jobs -o jsonpath='{.items[*].status.conditions[?(@.type=="Failed")].status}' | grep True >/dev/null
}

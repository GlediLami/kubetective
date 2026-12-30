CMD="scan"
change() { roll billing deployment/billing-api; }
shown() {
  kubectl -n billing get job billing-schema -o jsonpath='{.status.conditions[?(@.type=="Failed")].status}' | grep True >/dev/null
}

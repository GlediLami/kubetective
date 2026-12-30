CMD="investigate deployment/reports -n reports --since=60m"
change() {
  roll reports deployment/reports
  kubectl -n reports patch secret reports-db -p '{"stringData":{"password":"example-two"}}' >/dev/null
  release reports deployment/reports
}
shown() { event reports "statuscode: 404" && kubectl -n reports logs -l app=reports --tail=50 | grep "authentication failed" >/dev/null; }

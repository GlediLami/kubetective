CMD="investigate deployment/ledger -n ledger --since=60m"
change() {
  roll ledger deployment/ledger
  kubectl -n ledger patch deployment ledger -p '{"spec":{"template":{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":1000}}}}}' >/dev/null
}
shown() { waiting ledger ledger CrashLoopBackOff; }

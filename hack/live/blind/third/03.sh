CMD="investigate deployment/mailer -n mailer --since=60m"
change() {
  roll mailer deployment/mailer
  kubectl -n mailer patch deployment mailer -p '{"spec":{"template":{"spec":{"containers":[{"name":"app","securityContext":{"readOnlyRootFilesystem":true}}]}}}}' >/dev/null
}
shown() { waiting mailer mailer CrashLoopBackOff; }

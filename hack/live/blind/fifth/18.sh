CMD="scan -n backoffice"
change() {
  for d in quotes-pdf invoice-pdf smtp-relay mailer digest; do roll backoffice "deployment/$d"; done
  kubectl -n backoffice delete secret pdf-license >/dev/null
  kubectl -n backoffice patch deployment smtp-relay -p '{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null},"template":{"spec":{"containers":[{"name":"app","command":["sh","-c","echo \"smtp-relay: unknown option --tls-mode=strickt\" >&2; exit 2"]}]}}}}' >/dev/null
  kubectl -n backoffice delete pods -l 'app in (quotes-pdf,invoice-pdf)' --wait=false >/dev/null
}
shown() {
  waiting backoffice quotes-pdf CreateContainerConfigError && waiting backoffice invoice-pdf CreateContainerConfigError &&
    waiting backoffice smtp-relay CrashLoopBackOff && no_ready_pod backoffice mailer && no_ready_pod backoffice digest
}

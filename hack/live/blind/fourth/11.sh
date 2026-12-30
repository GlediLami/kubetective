CMD="investigate service/helpdesk -n helpdesk --since=60m"
change() {
  roll helpdesk deployment/helpdesk
  roll helpdesk deployment/mailbot
  kubectl -n helpdesk patch deployment helpdesk --type=json -p '[{"op":"replace","path":"/spec/template/spec/containers/0/command/2","value":"mkdir -p /w; echo ok >/w/index.html; echo listening on 3000; exec httpd -f -p 3000 -h /w"},{"op":"replace","path":"/spec/template/spec/containers/0/ports/0/containerPort","value":3000},{"op":"replace","path":"/spec/template/spec/containers/0/readinessProbe/httpGet/port","value":3000}]' >/dev/null
  roll helpdesk deployment/helpdesk
}
shown() { no_ready_pod helpdesk mailbot && roll helpdesk deployment/helpdesk 5s; }

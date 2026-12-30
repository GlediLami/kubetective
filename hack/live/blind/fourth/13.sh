CMD="investigate deployment/recommend -n recommend --since=60m"
change() { roll recommend deployment/recommend; }
late() {
  # shellcheck disable=SC2016
  kubectl -n recommend patch deployment recommend --type=json -p '[{"op":"replace","path":"/spec/template/spec/containers/0/command/2","value":"i=1; while [ $i -le 48 ]; do echo loading index part $i of 48; i=$((i+1)); sleep 10; done; mkdir -p /w; echo ok >/w/index.html; echo listening on 8080; exec httpd -f -p 8080 -h /w"}]' >/dev/null
}
late_shown() { event recommend "Startup probe failed"; }

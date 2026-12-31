CMD="investigate deployment/stock-api -n stock --since=60m"
change() {
  roll stock deployment/stock-api
  kubectl -n stock patch deployment stock-api --type=json -p '[{"op":"replace","path":"/spec/template/spec/containers/0/livenessProbe/httpGet/path","value":"/cgi-bin/deep"}]' >/dev/null
}
shown() { event stock "failed liveness probe, will be restarted"; }

CMD="investigate deployment/label-printer -n labels --since=60m"
change() {
  roll labels deployment/label-printer
  kubectl -n labels patch deployment label-printer --type=json -p '[{"op":"replace","path":"/spec/template/spec/containers/0/command","value":["/app/bin/label-server","--port=8080"]},{"op":"replace","path":"/spec/template/spec/containers/0/image","value":"busybox:1.37.0"}]' >/dev/null
}
shown() { event labels "no such file or directory" && waiting labels label-printer CrashLoopBackOff; }

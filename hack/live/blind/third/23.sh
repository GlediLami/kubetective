CMD="investigate deployment/suggest -n suggest --since=60m"
corefile() {
  kubectl -n kube-system get configmap coredns -o yaml | sed "$1" | kubectl replace -f - >/dev/null
  kubectl -n kube-system delete pod -l k8s-app=kube-dns >/dev/null
}
change() {
  roll suggest deployment/suggest
  release suggest deployment/suggest
  roll suggest deployment/suggest
  corefile 's/forward \. /forwrd . /'
}
shown() { no_ready_pod suggest suggest && logs suggest deployment/suggest "bad address"; }
clean() { corefile 's/forwrd \. /forward . /'; roll kube-system deployment/coredns; }

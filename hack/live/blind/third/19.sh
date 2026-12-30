CMD="investigate service/shop -n shopfront --since=60m"
SOAK=300
change() { roll shopfront deployment/shop; release shopfront deployment/shop; }
shown() {
  roll shopfront deployment/shop 5s &&
    [ -z "$(kubectl -n shopfront get service shop -o jsonpath='{.status.loadBalancer.ingress}')" ]
}

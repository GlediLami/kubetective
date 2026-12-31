CMD="scan -n commerce"
change() {
  for d in checkout shipping returns vouchers banners; do roll commerce "deployment/$d"; done
  kubectl -n commerce delete configmap common-env >/dev/null
  kubectl -n commerce delete pods --all --wait=false >/dev/null
}
shown() { for d in checkout shipping returns vouchers; do waiting commerce "$d" CreateContainerConfigError || return 1; done; }

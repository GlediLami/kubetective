CMD="investigate namespace/feature-812 --since=60m"
SOAK=720
change() {
  roll feature-812 deployment/preview
  kubectl delete namespace feature-812 --wait=false >/dev/null
}
shown() { kubectl get namespace feature-812 -o jsonpath='{.status.conditions[?(@.type=="NamespaceFinalizersRemaining")].status}' | grep True >/dev/null; }
clean() { kubectl -n feature-812 patch queue preview-events --type=merge -p '{"metadata":{"finalizers":null}}' >/dev/null; }

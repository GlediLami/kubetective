CMD="scan -n products"
SOAK=900
change() {
  roll products statefulset/products-nodes
  local uid now
  uid="$(kubectl -n products get searchcluster products -o jsonpath='{.metadata.uid}')"
  now="$(ago 0)"
  kubectl -n products patch searchcluster products --type=merge -p '{"spec":{"version":"1.36.99"}}' >/dev/null
  kubectl -n products patch statefulset products-nodes -p '{"metadata":{"ownerReferences":[{"apiVersion":"search.acme.example/v1","kind":"SearchCluster","name":"products","uid":"'"$uid"'","controller":true,"blockOwnerDeletion":true}]},"spec":{"template":{"spec":{"containers":[{"name":"node","image":"busybox:1.36.99"}]}}}}' >/dev/null
  status products searchcluster products '{"observedGeneration":2,"health":"yellow","readyNodes":1,"conditions":[{"type":"Ready","status":"False","reason":"NodesNotReady","message":"1 of 2 nodes ready","lastTransitionTime":"'"$now"'"}]}'
  release products deployment/products-api
}
shown() { waiting products products-nodes ImagePullBackOff; }

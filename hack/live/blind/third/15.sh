CMD="scan -n analytics"
change() {
  roll analytics deployment/dashboards
  local now
  now="$(ago 0)"
  status analytics postgrescluster main '{"observedGeneration":1,"readyInstances":2,"conditions":[{"type":"Ready","status":"True","reason":"ClusterIsReady","lastTransitionTime":"'"$now"'"},{"type":"Degraded","status":"False","reason":"AsExpected","lastTransitionTime":"'"$now"'"},{"type":"Progressing","status":"False","reason":"AsExpected","lastTransitionTime":"'"$now"'"}]}'
  status analytics postgrescluster reporting '{"observedGeneration":1,"readyInstances":0,"conditions":[{"type":"Ready","status":"False","reason":"Paused","message":"cluster is paused by spec.paused","lastTransitionTime":"'"$now"'"}]}'
  status analytics backup main-20261229 '{"phase":"Completed","conditions":[{"type":"Running","status":"False","reason":"Finished","lastTransitionTime":"'"$now"'"},{"type":"Failed","status":"False","reason":"Finished","lastTransitionTime":"'"$now"'"},{"type":"Complete","status":"True","reason":"Finished","lastTransitionTime":"'"$now"'"}]}'
}
# Created right before the scan, so it is really still starting.
late() {
  kubectl apply -f - >/dev/null <<'Y'
apiVersion: data.acme.example/v1
kind: PostgresCluster
metadata: {name: forecast, namespace: analytics}
spec: {instances: 2}
Y
  status analytics postgrescluster forecast '{"observedGeneration":1,"readyInstances":0,"conditions":[{"type":"Ready","status":"False","reason":"Creating","message":"creating primary instance forecast-1","lastTransitionTime":"'"$(ago 0)"'"}]}'
}
clean() { kubectl -n analytics delete postgrescluster forecast --ignore-not-found >/dev/null; }

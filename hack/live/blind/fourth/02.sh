CMD="scan -n members"
SOAK=360
change() {
  roll members deployment/members-api
  local t
  t="$(now)"
  status members mysqlcluster.db.acme.example members '{"state":"error","size":3,"ready":3,"message":["ErrorReconcile: volume of members-mysql cannot shrink from 20Gi to 10Gi, reconcile stopped"],"conditions":[{"type":"ready","status":"True","lastTransitionTime":"'"$t"'"},{"type":"error","status":"True","reason":"ErrorReconcile","message":"volume of members-mysql cannot shrink from 20Gi to 10Gi, reconcile stopped","lastTransitionTime":"'"$t"'"}]}'
  status members mysqlcluster.db.acme.example sessions '{"state":"ready","size":1,"ready":1,"conditions":[{"type":"initializing","status":"True","lastTransitionTime":"'"$t"'"},{"type":"ready","status":"True","lastTransitionTime":"'"$t"'"}]}'
}

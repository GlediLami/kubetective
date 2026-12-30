CMD="scan -n exports"
SOAK=900
change() {
  roll exports deployment/exporter
  local now
  now="$(ago 0)"
  status exports bucket.s3.acme.example exports '{"conditions":[{"type":"Synced","status":"False","reason":"ReconcileError","message":"create failed: AccessDenied: user platform-provisioner is not authorized to perform s3:CreateBucket","lastTransitionTime":"'"$now"'"},{"type":"Ready","status":"False","reason":"Creating","lastTransitionTime":"'"$now"'"}]}'
  status exports bucket.s3.acme.example avatars '{"conditions":[{"type":"Synced","status":"True","reason":"ReconcileSuccess","lastTransitionTime":"'"$now"'"},{"type":"Ready","status":"True","reason":"Available","lastTransitionTime":"'"$now"'"}]}'
}

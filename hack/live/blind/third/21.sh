CMD="scan -n seasonal"
change() {
  roll seasonal deployment/gift-cards
  roll seasonal deployment/landing
  local rev=main@sha1:58b0e6d1c94f7a23be05d8f1a6c37e9042d5b1fa
  status seasonal kustomization.kustomize.toolkit.fluxcd.io gift-cards '{"observedGeneration":1,"lastAppliedRevision":"'"$rev"'","lastAttemptedRevision":"'"$rev"'","conditions":[{"type":"Ready","status":"True","reason":"ReconciliationSucceeded","message":"Applied revision: '"$rev"'","observedGeneration":1,"lastTransitionTime":"'"$(ago 2880)"'"}]}'
}
clean() { kubectl -n seasonal delete kustomization.kustomize.toolkit.fluxcd.io gift-cards --ignore-not-found --timeout=60s >/dev/null; }

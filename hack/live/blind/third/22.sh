CMD="scan"
SOAK=180
change() {
  until_ok 300 ready_is flux-system kustomization.kustomize.toolkit.fluxcd.io status-page True
  roll status-page deployment/incident-feed
  kubectl -n flux-system patch gitrepository status-page --type=merge -p '{"spec":{"ref":{"tag":null,"branch":"release-7"}}}' >/dev/null
}
shown() {
  ready_is flux-system gitrepository status-page False &&
    ready_is flux-system kustomization.kustomize.toolkit.fluxcd.io status-page True
}
clean() { kubectl -n flux-system delete kustomization.kustomize.toolkit.fluxcd.io status-page --ignore-not-found --timeout=120s >/dev/null; }

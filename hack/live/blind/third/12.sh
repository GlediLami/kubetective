CMD="scan -n loyalty"
LIMIT=300
change() {
  until_ok 300 ready_is loyalty kustomization.kustomize.toolkit.fluxcd.io loyalty True
  roll loyalty deployment/points-export
  kubectl -n loyalty patch kustomization.kustomize.toolkit.fluxcd.io loyalty --type=json -p '[{"op":"add","path":"/spec/patches/-","value":{"target":{"kind":"Deployment","name":"podinfo"},"patch":"apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: podinfo}\nspec:\n  selector: {matchLabels: {team: loyalty}}\n  template:\n    metadata: {labels: {team: loyalty}}\n"}}]' >/dev/null
  release loyalty deployment/points-export
}
shown() { ready_is loyalty kustomization.kustomize.toolkit.fluxcd.io loyalty False && roll loyalty deployment/podinfo 5s; }
clean() { kubectl -n loyalty delete kustomization.kustomize.toolkit.fluxcd.io loyalty --ignore-not-found --timeout=120s >/dev/null; }

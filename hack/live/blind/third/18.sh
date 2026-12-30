CMD="investigate deployment/store -n store --since=60m"
change() {
  roll store deployment/store
  kubectl apply -f - >/dev/null <<'Y'
apiVersion: admissionregistration.k8s.io/v1
kind: MutatingWebhookConfiguration
metadata: {name: injector}
webhooks:
- name: inject.edge.acme.example
  admissionReviewVersions: [v1]
  sideEffects: None
  failurePolicy: Fail
  timeoutSeconds: 5
  namespaceSelector: {matchLabels: {proxy: enabled}}
  clientConfig: {service: {name: injector, namespace: edge-tools, path: /inject}}
  rules: [{apiGroups: [""], apiVersions: [v1], operations: [CREATE], resources: [pods]}]
Y
  release store deployment/store
}
shown() { event store "failed calling webhook"; }
clean() { kubectl delete mutatingwebhookconfiguration injector --ignore-not-found >/dev/null; }

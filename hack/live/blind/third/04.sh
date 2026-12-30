CMD="scan"
change() {
  roll wallet deployment/wallet
  kubectl apply -f - >/dev/null <<'Y'
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: image-rules}
webhooks:
- name: images.rules.acme.example
  admissionReviewVersions: [v1]
  sideEffects: None
  failurePolicy: Fail
  timeoutSeconds: 5
  namespaceSelector: {matchLabels: {checks: strict}}
  clientConfig: {service: {name: image-rules, namespace: policy-tools, path: /validate}}
  rules: [{apiGroups: [""], apiVersions: [v1], operations: [CREATE], resources: [pods]}]
---
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: usage-notes}
webhooks:
- name: usage.notes.acme.example
  admissionReviewVersions: [v1]
  sideEffects: None
  failurePolicy: Ignore
  timeoutSeconds: 2
  namespaceSelector: {matchLabels: {checks: strict}}
  clientConfig: {service: {name: usage-notes, namespace: policy-tools, path: /note}}
  rules: [{apiGroups: [""], apiVersions: [v1], operations: [CREATE], resources: [pods]}]
Y
}
clean() { kubectl delete validatingwebhookconfiguration image-rules usage-notes --ignore-not-found >/dev/null; }

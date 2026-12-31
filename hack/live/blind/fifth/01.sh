CMD="investigate deployment/signup -n signup --since=60m"
# The certificate of the backend comes from the new CA, the webhook still trusts the old one.
before() {
  local d
  d="$(mktemp -d)"
  for ca in old new; do
    openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=admission ca $ca" -keyout "$d/$ca.key" -out "$d/$ca.crt" 2>/dev/null
  done
  openssl req -newkey rsa:2048 -nodes -subj "/CN=image-check" -keyout "$d/tls.key" -out "$d/tls.csr" 2>/dev/null
  openssl x509 -req -days 30 -in "$d/tls.csr" -CA "$d/new.crt" -CAkey "$d/new.key" -CAcreateserial \
    -extfile <(echo "subjectAltName=DNS:image-check.admission.svc") -out "$d/tls.crt" 2>/dev/null
  kubectl create namespace admission >/dev/null
  kubectl -n admission create secret tls image-check-tls --cert="$d/tls.crt" --key="$d/tls.key" >/dev/null
  base64 -w0 "$d/old.crt" >"$STATE/ca-bundle"
  rm -r "$d"
}
change() {
  roll admission deployment/image-check
  roll signup deployment/signup
  kubectl apply -f - >/dev/null <<Y
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata: {name: image-check}
webhooks:
- name: images.check.acme.example
  admissionReviewVersions: [v1]
  sideEffects: None
  failurePolicy: Fail
  timeoutSeconds: 5
  namespaceSelector: {matchLabels: {images: checked}}
  clientConfig: {service: {name: image-check, namespace: admission, path: /validate}, caBundle: "$(cat "$STATE/ca-bundle")"}
  rules: [{apiGroups: [""], apiVersions: [v1], operations: [CREATE], resources: [pods]}]
Y
  release signup deployment/signup
}
shown() { event signup "unknown authority"; }
clean() { kubectl delete validatingwebhookconfiguration image-check --ignore-not-found >/dev/null; }

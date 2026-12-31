CMD="investigate deployment/docs -n docs-site --since=60m"
change() {
  roll docs-site deployment/docs
  kubectl apply -f - >/dev/null <<'Y'
apiVersion: v1
kind: ConfigMap
metadata: {name: docs-nginx, namespace: docs-site}
data:
  nginx.conf: |
    events {}
    http {
      include       /etc/nginx/mime.types;
      server { listen 80; root /usr/share/nginx/html; }
    }
Y
  kubectl -n docs-site patch deployment docs -p '{"spec":{"template":{"spec":{"volumes":[{"name":"conf","configMap":{"name":"docs-nginx"}}],"containers":[{"name":"nginx","volumeMounts":[{"name":"conf","mountPath":"/etc/nginx"}]}]}}}}' >/dev/null
}
shown() { waiting docs-site docs CrashLoopBackOff; }

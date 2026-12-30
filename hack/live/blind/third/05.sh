CMD="scan -n partner"
SOAK=900
shown() {
  roll partner deployment/portal 5s &&
    [ "$(kubectl -n partner get job import-2026-12 -o jsonpath='{.status.succeeded}')" = 1 ]
}

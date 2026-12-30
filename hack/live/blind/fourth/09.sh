CMD="scan -n archive"
shown() {
  [ "$(kubectl -n archive get job reindex -o jsonpath='{.status.succeeded}/{.status.failed}')" = 1/1 ] &&
    roll archive deployment/archive 5s
}

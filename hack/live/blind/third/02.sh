CMD="scan -n events"
SOAK=900
change() {
  roll events deployment/dispatcher
  status events broker events '{"observedGeneration":1,"phase":"Failed","message":"upgrade from 3.11 to 3.13 is not supported, upgrade to 3.12 first","currentVersion":"3.11"}'
  status events broker audit '{"observedGeneration":1,"phase":"Running","currentVersion":"3.11","lastError":"connection reset by peer while reading node stats"}'
}

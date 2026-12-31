CMD="investigate node/$C-worker3 --since=60m"
change() {
  roll nightly deployment/transcoder
  kubectl taint node "$C-worker3" maintenance=ssd-swap:NoSchedule >/dev/null
  release nightly deployment/transcoder
}
shown() { event nightly "untolerated taint"; }
clean() { kubectl taint node "$C-worker3" maintenance- >/dev/null; }

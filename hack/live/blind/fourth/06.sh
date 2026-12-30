CMD="investigate deployment/bookings -n bookings --since=60m"
SOAK=120
scheduler_gone() { [ -z "$(kubectl -n kube-system get pods -l component=kube-scheduler -o name)" ]; }
change() {
  roll bookings deployment/bookings
  roll bookings deployment/calendar
  docker exec "$(node)" mv /etc/kubernetes/manifests/kube-scheduler.yaml /etc/kubernetes/kube-scheduler.yaml
  until_ok 90 scheduler_gone
  release bookings deployment/bookings
}
shown() { kubectl -n bookings get pods -l app=bookings --no-headers | grep Pending >/dev/null; }
clean() {
  docker exec "$(node)" mv /etc/kubernetes/kube-scheduler.yaml /etc/kubernetes/manifests/kube-scheduler.yaml
  until_ok 90 kubectl -n kube-system wait --for=condition=Ready pod -l component=kube-scheduler --timeout=10s >/dev/null 2>&1
}

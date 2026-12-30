CMD="investigate deployment/fulfil -n fulfil --since=60m"
SOAK=120
shown() { no_ready_pod fulfil fulfil && kubectl -n fulfil logs -l app=fulfil -c wait-for-db --tail=20 | grep "waiting for fulfil-db" >/dev/null; }

CMD="investigate job/invoices-2025 -n backfill --since=60m"
shown() { [ "$(kubectl -n backfill get job invoices-2025 -o jsonpath='{.status.active}')" = 1 ]; }

CMD="investigate deployment/importer -n imports --since=60m"
change() {
  roll imports deployment/importer
  release imports deployment/imports-api
  docker exec -d "$(node)" bash -c 'echo $$ >/run/fourth-04.pid; while true; do sleep 15; pkill -9 -f "[h]ttpd -f -p 8093"; done'
}
shown() { waiting imports importer CrashLoopBackOff; }
clean() { docker exec "$(node)" bash -c 'kill -9 "$(cat /run/fourth-04.pid)"; rm -f /run/fourth-04.pid'; }

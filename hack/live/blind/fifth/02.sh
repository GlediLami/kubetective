CMD="investigate deployment/chat-ws -n chat --since=60m"
change() { roll chat deployment/chat-ws; }
late() { release chat deployment/chat-ws; }
late_shown() { roll chat deployment/chat-ws 5s && kubectl -n chat get pods --no-headers | grep Terminating >/dev/null; }
clean() { kubectl -n chat delete pods --all --grace-period=0 --force >/dev/null 2>&1; }

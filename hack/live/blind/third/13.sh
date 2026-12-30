CMD="investigate deployment/rates -n fx --since=60m"
SOAK=120
change() { roll fx deployment/ledger-view; release fx deployment/rates; }
shown() { no_ready_pod fx rates && logs fx deployment/rates "failed after 5s"; }

CMD="investigate cronjob/settle -n settlement --since=60m"
SOAK=300
shown() { event settlement "concurrency policy is Forbid"; }

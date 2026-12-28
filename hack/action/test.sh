#!/usr/bin/env bash
# Offline tests for hack/action/run.sh. kubectl, gh, curl and the released
# kubetective binary are stubs, so no cluster and no network is touched.
#
#   hack/action/test.sh
#
# Needs bash, jq, tar and git. Temp files stay in $TMPDIR for inspection.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
RUN="$HERE/run.sh"
T="$(mktemp -d "${TMPDIR:-/tmp}/kubetective-action.XXXXXX")"
SHA=0123456789abcdef0123456789abcdef01234567
MERGE_SHA=ffffffffffffffffffffffffffffffffffffffff
TOKEN=ghs_testtoken
pass=0
fail=0

# --- stubs -----------------------------------------------------------------------
mkdir -p "$T/stubs" "$T/release" "$T/pkg" "$T/workspace"
git init -q "$T/workspace"

cat > "$T/stubs/kubectl" <<'STUB'
#!/usr/bin/env bash
echo "kubectl $*" >> "$CASE/calls"
env | grep -q ghs_testtoken && echo "TOKEN LEAK kubectl" >> "$CASE/calls"
case " ${UNHEALTHY:-} " in
  *" $3 "*)
    printf '::set-output name=x::y\nfoo ##[add-mask]bar\nerror: timed out waiting for the condition\n' >&2
    exit 1 ;;
esac
echo "$3 successfully rolled out"
STUB

cat > "$T/stubs/curl" <<'STUB'
#!/usr/bin/env bash
echo "curl $*" >> "$CASE/calls"
[ -z "${CURL_FAILS:-}" ] || { echo "curl: (22) 404" >&2; exit 22; }
out=""
while [ $# -gt 1 ]; do [ "$1" != -o ] || out="$2"; shift; done
cp "${RELEASE_DIR:?}/$(basename "$1")" "$out"
STUB

cat > "$T/stubs/uname" <<'STUB'
#!/usr/bin/env bash
if [ "$1" = -s ]; then echo Linux; else echo x86_64; fi
STUB

cat > "$T/stubs/gh" <<'STUB'
#!/usr/bin/env bash
echo "gh $*" >> "$CASE/calls"
[ "${GH_TOKEN:-}" = ghs_testtoken ] || { echo "no token" >&2; exit 4; }
denied() { echo '{"message":"Resource not accessible by integration"}'; echo "gh: HTTP 403" >&2; exit 1; }
input=""
prev=""
for a in "$@"; do [ "$prev" != --input ] || input="$a"; prev="$a"; done
case "$*" in
  *graphql*) if [ -n "${VIEWER:-}" ]; then echo "{\"data\":{\"viewer\":{\"login\":\"$VIEWER\"}}}"; else denied; fi ;;
  *"--method POST"* | *"--method PATCH"*)
    [ -z "${COMMENT_DENIED:-}" ] || denied
    jq -r .body "$input" > "$CASE/body"
    echo '{}' ;;
  *"/comments?per_page"*) cat "${COMMENTS:-/dev/null}" ;;
  */pulls) printf '%s\n' "${PULLS:-[]}" ;;
  *) echo "unexpected gh call" >&2; exit 9 ;;
esac
STUB

cat > "$T/pkg/kubetective" <<'STUB'
#!/usr/bin/env bash
echo "kubetective $*" >> "$CASE/calls"
echo "prometheus=${KUBETECTIVE_PROMETHEUS:-}" >> "$CASE/calls"
env | grep -q ghs_testtoken && echo "TOKEN LEAK kubetective" >> "$CASE/calls"
echo "::error::from the cluster" >&2
[ -z "${NO_DATA:-}" ] || { echo "**No verdict.**"; echo "error: the target could not be read" >&2; exit 3; }
[ -z "${INVESTIGATE_FAILS:-}" ] || { echo "half a report"; echo "Error: connect to cluster: secret detail" >&2; exit 1; }
printf '## INCIDENT: `%s`\n\n**The image tag is wrong** commit abc1234\n' "$2"
if [ -n "${BIG:-}" ]; then
  echo "<details><summary>TIMELINE</summary>"
  awk 'BEGIN { for (i = 0; i < 20000; i++) print "| row " i " é |" }'
  echo "</details>"
fi
exit "${VERDICT_EXIT:-0}"
STUB
chmod +x "$T"/stubs/* "$T/pkg/kubetective"

name=kubetective_1.1.0_linux_amd64.tar.gz
tar -czf "$T/release/$name" -C "$T/pkg" kubetective
digest() { if command -v sha256sum > /dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }
{
  echo "$(digest "$T/release/$name")  $name"
  echo "$(printf x | { cat > "$T/x"; digest "$T/x"; })  $name.sbom.json"
} > "$T/release/kubetective_1.1.0_checksums.txt"
cp -R "$T/release" "$T/release-bad"
printf tampered >> "$T/release-bad/$name"
cp -R "$T/release" "$T/release-unlisted"
echo "$(digest "$T/x")  $name.sbom.json" > "$T/release-unlisted/kubetective_1.1.0_checksums.txt"

echo "{\"pull_request\":{\"number\":7,\"head\":{\"sha\":\"$SHA\"}}}" > "$T/pr.json"
echo '{"ref":"refs/heads/main"}' > "$T/push.json"
echo "{\"workflow_run\":{\"head_sha\":\"$SHA\"}}" > "$T/workflow_run.json"

# --- harness ---------------------------------------------------------------------

# run <case> [VAR=value...]: one action run in a clean environment. Sets $C, $rc.
run() {
  C="$T/case-$1"
  shift
  mkdir -p "$C/tmp"
  : > "$C/calls"; : > "$C/output"; : > "$C/summary"
  rc=0
  env -i PATH="$T/stubs:$PATH" HOME="$T" CASE="$C" RUNNER_TEMP="$C/tmp" RELEASE_DIR="$T/release" \
    GITHUB_OUTPUT="$C/output" GITHUB_STEP_SUMMARY="$C/summary" GITHUB_WORKSPACE="$T/workspace" \
    GITHUB_REPOSITORY=acme/shop GITHUB_SHA="$MERGE_SHA" GITHUB_RUN_ID=42 GITHUB_WORKFLOW=deploy \
    GITHUB_JOB=prod GITHUB_SERVER_URL=https://github.com GITHUB_EVENT_PATH="$T/pr.json" \
    KT_TARGET=deployment/checkout KT_NAMESPACE=prod KT_TIMEOUT=5m KT_SINCE= KT_VERSION=v1.1.0 \
    KT_CONTEXT= KT_GIT_REPO= KT_COMMENT=true KT_GITHUB_TOKEN="$TOKEN" KT_PROMETHEUS_URL= \
    "$@" "$BASH" "$RUN" > "$C/log" 2>&1 || rc=$?
}

check() { # check <what> <command...>
  local what="$1"
  shift
  if "$@"; then
    pass=$((pass + 1))
  else
    fail=$((fail + 1))
    echo "FAIL  ${C##*/case-}: $what"
    sed 's/^/      /' "$C/log" | tail -n 15
  fi
}
has() { grep -qF -e "$2" "$C/$1"; }
hasnt() { ! grep -qF -e "$2" "$C/$1"; }
exits() { [ "$rc" -eq "$1" ]; }
result() { [ "$(sed -n 's/^result=//p' "$C/output" | tail -n 1)" = "$1" ]; }
section() { echo "== $*"; }

# comments <file> <id:login:body>...: a page of issue comments
comments() {
  local f="$1" c
  shift
  for c in "$@"; do
    jq -n --arg c "$c" '$c | capture("^(?<id>[0-9]+)~(?<l>[^~]*)~(?<b>(.|\n)*)$") | {id: (.id | tonumber), user: {login: .l}, body: .b}'
  done | jq -s . > "$f"
}

# --- cases -----------------------------------------------------------------------

section healthy
run healthy
check "exits 0" exits 0
check "result is healthy" result healthy
check "waits with the full timeout" grep -qE 'kubectl rollout status deployment/checkout -n prod --timeout=(300|299)s$' "$C/calls"
check "downloads nothing" hasnt calls "curl "
check "writes no comment" hasnt calls "--method"

section "failed, new comment"
echo '[]' > "$T/none.json"
run failed UNHEALTHY=deployment/checkout COMMENTS="$T/none.json" KT_CONTEXT=arn:aws:eks:eu-west-1:1:cluster/x \
  KT_PROMETHEUS_URL=http://user:pw@prom:9090
check "exits 1" exits 1
check "result is failed" result failed
check "investigates with the contract flags" has calls \
  "kubetective investigate deployment/checkout -n prod --since=30m --format=markdown --exit-code=critical --git-repo=$T/workspace --context=arn:aws:eks:eu-west-1:1:cluster/x"
check "passes prometheus by environment" has calls "prometheus=http://user:pw@prom:9090"
check "does not print the prometheus url" hasnt log "user:pw"
check "creates the comment on the event PR" has calls "--method POST repos/acme/shop/issues/7/comments"
check "comment starts with the marker" grep -qE '^<!-- kubetective-action:[0-9a-f]{64} -->$' <(head -n 1 "$C/body")
check "comment has the cause" has body "The image tag is wrong"
check "comment names the head commit, not the merge commit" has body "Deployed commit: $SHA"
check "comment does not leak the context" hasnt body "arn:aws"
check "summary has the cause" has summary "The image tag is wrong"
check "report output is a file" test -f "$(sed -n 's/^report=//p' "$C/output")"
check "tool output cannot be a workflow command" hasnt log "##["
check "only our own workflow commands" test -z "$(grep -E '^[[:space:]]*::' "$C/log" | grep -vE '^::(error|warning) title=KubeTective::' || true)"
check "token stays with gh" hasnt calls "TOKEN LEAK"
check "download is https only" has calls "--proto =https --proto-redir =https"
MARKER="$(head -n 1 "$C/body")"

section "failed, comment updated in place"
comments "$T/ours.json" "1~mallory~$MARKER
fake" "2~github-actions[bot]~other comment quoting $MARKER" "3~github-actions[bot]~$MARKER
old text"
run updated UNHEALTHY=deployment/checkout COMMENTS="$T/ours.json" KT_CONTEXT=arn:aws:eks:eu-west-1:1:cluster/x
check "exits 1" exits 1
check "updates our comment" has calls "--method PATCH repos/acme/shop/issues/comments/3 "
check "creates no second comment" hasnt calls "--method POST"

comments "$T/fake.json" "1~mallory~$MARKER"
run forged UNHEALTHY=deployment/checkout COMMENTS="$T/fake.json" KT_CONTEXT=arn:aws:eks:eu-west-1:1:cluster/x
check "never edits a comment of someone else" hasnt calls "--method PATCH"
check "creates its own instead" has calls "--method POST"

run other-key UNHEALTHY=deployment/checkout COMMENTS="$T/ours.json" KT_NAMESPACE=staging
check "another namespace gets its own comment" has calls "--method POST"

comments "$T/app.json" "4~my-app[bot]~$MARKER"
run app-token UNHEALTHY=deployment/checkout COMMENTS="$T/app.json" "VIEWER=my-app[bot]" KT_CONTEXT=arn:aws:eks:eu-west-1:1:cluster/x
check "a custom token updates its own comment" has calls "--method PATCH repos/acme/shop/issues/comments/4 "

section recovery
run recovery COMMENTS="$T/ours.json" KT_CONTEXT=arn:aws:eks:eu-west-1:1:cluster/x
check "exits 0" exits 0
check "updates the old comment" has calls "--method PATCH repos/acme/shop/issues/comments/3 "
check "says healthy" has body "### Rollout healthy"
check "keeps the marker" has body "$MARKER"

section "install problems"
run bad-checksum UNHEALTHY=deployment/checkout COMMENTS="$T/none.json" RELEASE_DIR="$T/release-bad"
check "exits 1" exits 1
check "says why" has log "does not match"
check "never runs the binary" hasnt calls "kubetective investigate"
check "never unpacks the archive" test -z "$(find "$C/tmp" -name kubetective)"
check "still reports the rollout failure" has body "Rollout failed"
run unlisted UNHEALTHY=deployment/checkout RELEASE_DIR="$T/release-unlisted"
check "exits 1 when the file is not in the checksums" exits 1
check "never runs the binary" hasnt calls "kubetective investigate"
run download UNHEALTHY=deployment/checkout CURL_FAILS=1
check "exits 1 when the download fails" exits 1
check "names the rollout failure too" has log "Rollout failed: deployment/checkout"

section "investigation error"
run investigation UNHEALTHY=deployment/checkout COMMENTS="$T/none.json" INVESTIGATE_FAILS=1
check "exits 1" exits 1
check "result is failed" result failed
check "says both things" has log "The rollout of deployment/checkout failed and the investigation failed too"
check "comment is still written" has body "Rollout failed"
check "error detail stays out of the comment" hasnt body "secret detail"
check "partial report is dropped" hasnt body "half a report"
check "error detail is in the log" has log "  | Error: connect to cluster"

run no-data UNHEALTHY=deployment/checkout COMMENTS="$T/none.json" NO_DATA=1
check "exits 1" exits 1
check "is an error" has log "could not read the target"
check "comment has the report without a verdict" has body "**No verdict.**"
run critical UNHEALTHY=deployment/checkout COMMENTS="$T/none.json" VERDICT_EXIT=2
check "exits 1" exits 1
check "a critical verdict is not an investigation error" hasnt log "investigation"
check "comment has the cause" has body "The image tag is wrong"

section "pull request lookup"
pulls='[{"number":11,"base":{"repo":{"full_name":"acme/shop"}}},{"number":12,"base":{"repo":{"full_name":"other/fork"}}}]'
run push UNHEALTHY=deployment/checkout COMMENTS="$T/none.json" GITHUB_EVENT_PATH="$T/push.json" GITHUB_SHA="$SHA" PULLS="$pulls"
check "asks for the PRs of the commit" has calls "repos/acme/shop/commits/$SHA/pulls"
check "comments on the PR of this repo" has calls "--method POST repos/acme/shop/issues/11/comments"
check "ignores the PR of another repo" hasnt calls "issues/12/"
run workflow-run UNHEALTHY=deployment/checkout COMMENTS="$T/none.json" GITHUB_EVENT_PATH="$T/workflow_run.json" PULLS="$pulls"
check "workflow_run uses its head commit" has calls "repos/acme/shop/commits/$SHA/pulls"
run no-pr UNHEALTHY=deployment/checkout GITHUB_EVENT_PATH="$T/push.json"
check "exits 1 without a PR" exits 1
check "summary is still written" has summary "The image tag is wrong"
check "no comment" hasnt calls "--method"
check "no warning" hasnt log "::warning"

section "comment denied or switched off"
run denied UNHEALTHY=deployment/checkout COMMENTS="$T/none.json" COMMENT_DENIED=1
check "still exits 1" exits 1
check "is a warning" has log "::warning title=KubeTective::Could not read or write"
check "summary is still written" has summary "The image tag is wrong"
run denied-healthy COMMENTS="$T/ours.json" COMMENT_DENIED=1
check "does not fail a healthy rollout" exits 0
run comment-off UNHEALTHY=deployment/checkout KT_COMMENT=false
check "comment=false never calls gh" hasnt calls "gh "
check "comment=false still exits 1" exits 1

section "several targets"
run several UNHEALTHY="statefulset/db daemonset/agent" COMMENTS="$T/none.json" BIG=1 \
  KT_TARGET="$(printf 'deployment/checkout statefulset/db\ndaemonset/agent\nstatefulset/db\n')"
check "exits 1" exits 1
check "waits once per target" test "$(grep -c 'kubectl rollout' "$C/calls")" -eq 3
check "investigates only the failed ones" test "$(grep -c 'kubetective investigate' "$C/calls")" -eq 2
check "both are in the comment" test "$(grep -c '^## INCIDENT' "$C/body")" -eq 2
check "healthy one is named" has body 'Healthy: `deployment/checkout`'
check "comment is under the limit" test "$(wc -c < "$C/body")" -lt 65536
check "comment says it was cut" has body "Cut here because of the size limit"
check "cut <details> blocks are closed" test "$(grep -c '</details>' "$C/body")" -eq 2
check "summary is complete" has summary "| row 19999"

section "other inputs"
run long UNHEALTHY=deployment/checkout KT_TIMEOUT=1h30m
check "since covers a long timeout" has calls "--since=6000s"
run since UNHEALTHY=deployment/checkout KT_SINCE=2h
check "since is passed on" has calls "--since=2h "
git -C "$T/workspace" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m one
git -C "$T/workspace" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m two
git clone -q --depth 1 "file://$T/workspace" "$T/workspace/shallow"
run shallow UNHEALTHY=deployment/checkout KT_GIT_REPO=shallow
check "warns about a shallow checkout" has log "fetch-depth: 0"
check "relative git-repo starts at the workspace" has calls "--git-repo=$T/workspace/shallow"

section "hostile inputs"
n=0
reject() { # reject <VAR=value>
  n=$((n + 1))
  run "hostile-$n" UNHEALTHY=deployment/checkout "$1"
  check "rejects $(printf %q "$1")" exits 1
  check "nothing ran for $(printf %q "$1")" test ! -s "$C/calls"
  check "result is failed" result failed
  check "one escaped error line" test "$(grep -c . "$C/log")" -eq 1
}
reject "KT_TARGET="
reject "KT_TARGET=pod/checkout"
reject "KT_TARGET=--kubeconfig=/etc/passwd"
reject "KT_TARGET=deployment/checkout --all"
reject "KT_TARGET=deployment/-x"
reject "KT_TARGET=deployment/a;touch\$IFS$T/pwned"
reject "KT_TARGET=deployment/\$(touch $T/pwned)"
reject "KT_TARGET=deployment/a,deployment/b"
reject "KT_TARGET=deployment/a/b"
reject "KT_TARGET=/*"
reject "KT_NAMESPACE=-A"
reject "KT_NAMESPACE=prod kube-system"
reject "KT_NAMESPACE=prod
::error::injected"
reject "KT_TIMEOUT=0s"
reject "KT_TIMEOUT=-5m"
reject "KT_TIMEOUT=5"
reject "KT_TIMEOUT=5m --all"
reject "KT_SINCE=\$(id)"
reject "KT_VERSION=latest"
reject "KT_VERSION=v1.0.3"
reject "KT_VERSION=v1.1.0/../../evil"
reject "KT_VERSION="
reject "KT_CONTEXT=--token=x"
reject "KT_CONTEXT=a b"
reject "KT_GIT_REPO=--upload-pack=x"
reject "KT_GIT_REPO=/does/not/exist"
reject "KT_COMMENT=yes"
reject "KT_PROMETHEUS_URL=file:///etc/passwd"
reject "KT_PROMETHEUS_URL=--config=x"
check "no injected command ran" test ! -e "$T/pwned"

section "action.yml"
C="$T"
: > "$C/log"
check "no expression inside a run line" test -z "$(grep -nE '^ *(- )?run:.*\$\{\{' "$HERE/../../action.yml" || true)"
check "every run is one line, so the check above sees it all" test -z "$(grep -nE '^ *(- )?run: *[|>]' "$HERE/../../action.yml" || true)"
for v in $(grep -oE 'KT_[A-Z_]+' "$HERE/../../action.yml" | sort -u); do
  check "$v is read by run.sh" grep -q "$v" "$RUN"
done

echo
echo "$pass passed, $fail failed (files in $T)"
[ "$fail" -eq 0 ]

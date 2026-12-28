#!/usr/bin/env bash
# The body of the GitHub Action (action.yml, docs/github-action.md).
#
# Waits for a rollout. When it fails: investigates, writes the job summary,
# keeps one pull request comment up to date, and exits 1 so the deploy fails.
# Nothing after the rollout check can turn a failed rollout into a success.
#
# Works with bash 3.2, because macOS runners have that. Tests: hack/action/test.sh.
set -euo pipefail
export LC_ALL=C

readonly RELEASES="https://github.com/GlediLami/kubetective/releases/download"
readonly MAX_TARGETS=20
readonly MAX_COMMENT=64000 # bytes. GitHub's limit is 65536 characters.
readonly MAX_SUMMARY=900000 # bytes. GitHub's limit is 1 MiB per step.
readonly INVESTIGATE_LIMIT=300 # seconds per target

# Keep the token away from every child process except gh.
token="${KT_GITHUB_TOKEN:-}"
unset KT_GITHUB_TOKEN

# --- output helpers --------------------------------------------------------------

# Escape a message for a workflow command.
escape() {
  local s="$1" pct='%' cr=$'\r' nl=$'\n'
  s=${s//"$pct"/%25}
  s=${s//"$cr"/%0D}
  s=${s//"$nl"/%0A}
  printf '%s' "$s"
}
annotate() { printf '::%s title=KubeTective::%s\n' "$1" "$(escape "$2")"; }
warn() { annotate warning "$1"; }
die() {
  annotate error "$1"
  exit 1
}

# Copy stdin to the job log so that no line can be read as a workflow command.
# The runner accepts "::cmd::" at the start of a line and "##[cmd]" anywhere.
log_stream() {
  local line cr=$'\r' v1='##[' safe='## ['
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line//"$cr"/ }
    line=${line//"$v1"/$safe}
    printf '  | %s\n' "$line"
  done
}

set_output() { printf '%s=%s\n' "$1" "$2" >> "$GITHUB_OUTPUT"; }

sha256() {
  if command -v sha256sum > /dev/null; then sha256sum; else shasum -a 256; fi | cut -d' ' -f1
}

# seconds <duration>: 90s, 5m, 1h30m. Fails on anything else and on zero,
# because kubectl reads a zero timeout as "wait forever".
seconds() {
  local re='^(([0-9]{1,4})h)?(([0-9]{1,5})m)?(([0-9]{1,6})s)?$' n
  [ -n "$1" ] && [[ "$1" =~ $re ]] || return 1
  n=$((10#${BASH_REMATCH[2]:-0} * 3600 + 10#${BASH_REMATCH[4]:-0} * 60 + 10#${BASH_REMATCH[6]:-0}))
  [ "$n" -gt 0 ] || return 1
  printf '%s' "$n"
}

# --- inputs ----------------------------------------------------------------------

targets=()
read_inputs() {
  local re t seen

  re='^(deployment|statefulset|daemonset)/[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$'
  set -f
  # shellcheck disable=SC2086 # split on whitespace, globbing is off
  set -- ${KT_TARGET:-}
  set +f
  [ $# -gt 0 ] || die "The target input is empty. Use kind/name, for example deployment/checkout."
  [ $# -le "$MAX_TARGETS" ] || die "Too many targets. The limit is $MAX_TARGETS."
  seen=" "
  for t in "$@"; do
    [[ "$t" =~ $re ]] || die "Invalid target '$t'. Use deployment/NAME, statefulset/NAME or daemonset/NAME."
    case "$seen" in *" $t "*) continue ;; esac
    seen="$seen$t "
    targets+=("$t")
  done

  namespace="${KT_NAMESPACE:-default}"
  re='^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$'
  [[ "$namespace" =~ $re ]] || die "Invalid namespace '$namespace'."

  timeout_s="$(seconds "${KT_TIMEOUT:-5m}")" || die "Invalid timeout '${KT_TIMEOUT:-}'. Use a duration such as 5m."

  since="${KT_SINCE:-}"
  if [ -n "$since" ]; then
    seconds "$since" > /dev/null || die "Invalid since '$since'. Use a duration such as 30m."
  elif [ $((timeout_s + 600)) -gt 1800 ]; then
    since="$((timeout_s + 600))s"
  else
    since="30m"
  fi

  version="${KT_VERSION:-}"
  re='^v(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})(-[0-9A-Za-z][0-9A-Za-z.]{0,30})?$'
  [[ "$version" =~ $re ]] || die "Invalid version '$version'. Use a release tag such as v1.1.0."
  if [ "${BASH_REMATCH[1]}" -lt 1 ] || { [ "${BASH_REMATCH[1]}" -eq 1 ] && [ "${BASH_REMATCH[2]}" -lt 1 ]; }; then
    die "KubeTective $version is too old for this action. Use v1.1.0 or later."
  fi

  context="${KT_CONTEXT:-}"
  re='^[A-Za-z0-9_][A-Za-z0-9_.:/@+-]{0,252}$'
  [ -z "$context" ] || [[ "$context" =~ $re ]] || die "Invalid context '$context'."

  comment="${KT_COMMENT:-true}"
  case "$comment" in true | false) ;; *) die "Invalid comment '$comment'. Use true or false." ;; esac

  # The URL can carry a password, so it is never printed or put on a command line.
  re='^https?://[^[:space:][:cntrl:]]+$'
  if [ -n "${KT_PROMETHEUS_URL:-}" ]; then
    [[ "$KT_PROMETHEUS_URL" =~ $re ]] || die "Invalid prometheus-url. It must start with http:// or https://."
    export KUBETECTIVE_PROMETHEUS="$KT_PROMETHEUS_URL"
  fi

  git_repo="${KT_GIT_REPO:-}"
  if [ -n "$git_repo" ]; then
    case "$git_repo" in
      -* | *[[:cntrl:]]*) die "Invalid git-repo '$git_repo'." ;;
      /*) ;;
      *) git_repo="${GITHUB_WORKSPACE:-$PWD}/$git_repo" ;;
    esac
    [ -d "$git_repo" ] || die "git-repo '$git_repo' is not a directory."
  elif [ -e "${GITHUB_WORKSPACE:-}/.git" ]; then
    git_repo="$GITHUB_WORKSPACE"
  fi
}

# --- rollout ---------------------------------------------------------------------

# wait_rollout <target> <deadline>. All targets share one deadline. A target
# that is reached late still gets 5 seconds, enough to see that it is healthy.
wait_rollout() {
  local left=$(($2 - SECONDS)) args
  [ "$left" -ge 5 ] || left=5
  args=(rollout status "$1" -n "$namespace" "--timeout=${left}s")
  [ -z "$context" ] || args+=("--context=$context")
  kubectl "${args[@]}" 2>&1 | log_stream
}

# --- install ---------------------------------------------------------------------

fetch() {
  curl -fsSL --proto '=https' --proto-redir '=https' --tlsv1.2 \
    --retry 3 --connect-timeout 15 --max-time 180 -o "$2" -- "$1" 2>&1 | log_stream
}

# Download the release into $work and check it. Sets $bin. Any doubt is a
# failure: a binary that does not match its checksum is never unpacked.
install_kubetective() {
  local os arch name sums want got
  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) install_error="this runner system is not supported, use Linux or macOS"; return 1 ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) install_error="this runner architecture is not supported"; return 1 ;;
  esac
  name="kubetective_${version#v}_${os}_${arch}.tar.gz"
  sums="kubetective_${version#v}_checksums.txt"

  install_error="could not download $version"
  fetch "$RELEASES/$version/$sums" "$work/checksums.txt" || return 1
  fetch "$RELEASES/$version/$name" "$work/$name" || return 1

  install_error="$sums has no usable entry for $name"
  want="$(awk -v f="$name" '$2 == f || $2 == "*" f { print $1 }' "$work/checksums.txt")" || return 1
  [[ "$want" =~ ^[0-9a-f]{64}$ ]] || return 1
  install_error="the checksum of $name does not match, the file was not used"
  got="$(sha256 < "$work/$name")" || return 1
  [ "$got" = "$want" ] || return 1

  install_error="could not unpack $name"
  mkdir "$work/bin" || return 1
  tar -xzf "$work/$name" -C "$work/bin" kubetective 2>&1 | log_stream || return 1
  [ -f "$work/bin/kubetective" ] && [ ! -L "$work/bin/kubetective" ] || return 1
  chmod 0755 "$work/bin/kubetective" || return 1
  bin="$work/bin/kubetective"
}

# --- investigation ---------------------------------------------------------------

# investigate <target> <outfile>. Returns 0 with a report, 3 when the target
# could not be read (the report then lists what was missing), 1 without a report.
investigate() {
  local args limit=() rc=0
  # With --exit-code, 2 means a critical verdict and 3 means no verdict.
  args=(investigate "$1" -n "$namespace" "--since=$since" --format=markdown --exit-code=critical)
  [ -z "$git_repo" ] || args+=("--git-repo=$git_repo")
  [ -z "$context" ] || args+=("--context=$context")
  ! command -v timeout > /dev/null || limit=(timeout "$INVESTIGATE_LIMIT")
  # stdout is the report, stderr goes to the job log.
  { ${limit[@]+"${limit[@]}"} "$bin" "${args[@]}" 2>&1 > "$2" | log_stream; } || rc=$?
  [ -s "$2" ] || return 1
  case "$rc" in 0 | 2) return 0 ;; 3) return 3 ;; *) return 1 ;; esac
}

# truncate_md <bytes> <file>: whole lines up to the limit. Closes a <details>
# block that the cut left open, or it would hide everything after it.
truncate_md() {
  awk -v max="$1" '
    { n += length($0) + 1 }
    n > max { cut = 1; exit }
    { print; open += gsub(/<details>/, "&") - gsub(/<\/details>/, "&") }
    END {
      if (!cut) exit
      if (open > 0) print "\n</details>"
      print "\n_Cut here because of the size limit._"
    }' "$2"
}

# --- pull request comment --------------------------------------------------------

gh_api() {
  GH_TOKEN="$token" GH_PROMPT_DISABLED=1 gh api "$@" 2> >(log_stream >&2)
}

event() { # event <jq filter>
  [ -f "${GITHUB_EVENT_PATH:-}" ] || return 0
  jq -r "$1 // empty" "$GITHUB_EVENT_PATH" 2> /dev/null || true
}

# The commit that was deployed. On pull_request events GITHUB_SHA is a merge
# commit nobody knows, and on workflow_run it is the head of the default branch.
find_sha() {
  local s
  s="$(event '.pull_request.head.sha // .workflow_run.head_sha')"
  [ -n "$s" ] || s="${GITHUB_SHA:-}"
  [[ "$s" =~ ^[0-9a-f]{40}([0-9a-f]{24})?$ ]] || s=""
  printf '%s' "$s"
}

# Print the pull request numbers, one per line.
find_prs() {
  local n
  n="$(event '.pull_request.number')"
  if [ -z "$n" ] && [ -n "$sha" ]; then
    n="$(gh_api "repos/$GITHUB_REPOSITORY/commits/$sha/pulls" |
      jq -r --arg repo "$GITHUB_REPOSITORY" '[.[] | select(.base.repo.full_name == $repo) | .number] | .[:5][]')" || return 1
  fi
  printf '%s\n' "$n" | { grep -E '^[1-9][0-9]*$' || true; }
}

# The login that this token writes comments as.
find_login() {
  local l
  l="$(GH_TOKEN="$token" gh api graphql -f query='{viewer{login}}' 2> /dev/null | jq -r '.data.viewer.login // empty' 2> /dev/null)" || l=""
  [[ "$l" =~ ^[A-Za-z0-9_-]+(\[bot\])?$ ]] || l="github-actions[bot]"
  printf '%s' "$l"
}

# sync_comment <body file> <create|update-only>. Returns 1 when GitHub refused.
sync_comment() {
  local prs pr id login failed=0
  prs="$(find_prs)" || return 1
  if [ -z "$prs" ]; then
    echo "No pull request belongs to this run, so there is no comment."
    return 0
  fi
  login="$(find_login)"
  jq -Rs '{body: .}' "$1" > "$work/body.json" || return 1
  for pr in $prs; do
    # Only a comment that starts with our marker and was written by this same
    # login is ever changed. Anyone can paste the marker, nobody can fake both.
    if ! id="$(gh_api --paginate "repos/$GITHUB_REPOSITORY/issues/$pr/comments?per_page=100" |
      jq -rs --arg m "$marker" --arg l "$login" \
        '[.[][] | select(.user.login == $l and ((.body // "") | startswith($m))) | .id][0] // empty')"; then
      failed=1
      continue
    fi
    if [[ "$id" =~ ^[0-9]+$ ]]; then
      gh_api --method PATCH "repos/$GITHUB_REPOSITORY/issues/comments/$id" --input "$work/body.json" > /dev/null || failed=1
    elif [ "$2" = create ]; then
      gh_api --method POST "repos/$GITHUB_REPOSITORY/issues/$pr/comments" --input "$work/body.json" > /dev/null || failed=1
    fi
  done
  return "$failed"
}

comment_or_warn() {
  [ "$comment" = true ] || return 0
  if [ -z "$token" ]; then
    warn "No github-token, so the pull request comment was skipped."
  elif ! command -v gh > /dev/null || ! command -v jq > /dev/null; then
    warn "The pull request comment needs gh and jq on the runner, so it was skipped."
  elif ! [[ "${GITHUB_REPOSITORY:-}" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then
    warn "GITHUB_REPOSITORY is not set, so the pull request comment was skipped."
  elif ! sync_comment "$@"; then
    warn "Could not read or write the pull request comment. The job needs 'pull-requests: write' and 'contents: read'. Runs from forks do not get write access."
  fi
}

# The last line of every comment and report: which commit, which run.
footer() {
  local url="${GITHUB_SERVER_URL:-https://github.com}/${GITHUB_REPOSITORY:-}/actions/runs/${GITHUB_RUN_ID:-}"
  [ -z "$sha" ] || printf 'Deployed commit: %s. ' "$sha"
  printf '[Workflow run](%s)\n' "$url"
}

list_targets() { # `a`, `b`
  local t sep=""
  for t in "$@"; do
    # shellcheck disable=SC2016 # literal backticks
    printf '%s`%s`' "$sep" "$t"
    sep=", "
  done
}

# --- main ------------------------------------------------------------------------

: "${RUNNER_TEMP:?RUNNER_TEMP is not set, this script runs inside GitHub Actions}"
: "${GITHUB_OUTPUT:?GITHUB_OUTPUT is not set, this script runs inside GitHub Actions}"

# Written first, so an early exit still reports a failure. The last value wins.
set_output result failed

read_inputs
command -v kubectl > /dev/null || die "kubectl is not on the runner. Install it before this step."
work="$(mktemp -d "$RUNNER_TEMP/kubetective.XXXXXX")"
sha="$(find_sha)"

# One comment per workflow, job, context, namespace and set of targets.
key="$({
  printf '%s\n' "${GITHUB_WORKFLOW:-}" "${GITHUB_JOB:-}" "$context" "$namespace"
  printf '%s\n' "${targets[@]}" | sort
} | sha256)"
marker="<!-- kubetective-action:$key -->"

failed=()
healthy=()
deadline=$((SECONDS + timeout_s))
for t in "${targets[@]}"; do
  echo "Waiting for $t in namespace $namespace"
  if wait_rollout "$t" "$deadline"; then healthy+=("$t"); else failed+=("$t"); fi
done

if [ ${#failed[@]} -eq 0 ]; then
  echo "Rollout healthy: ${healthy[*]}"
  {
    printf '%s\n### Rollout healthy: %s in `%s`\n\n' "$marker" "$(list_targets "${healthy[@]}")" "$namespace"
    printf 'An earlier run reported a failure here. The rollout is healthy now.\n\n'
    footer
  } > "$work/comment.md"
  comment_or_warn "$work/comment.md" update-only
  set_output result healthy
  exit 0
fi

annotate error "Rollout failed: ${failed[*]} in namespace $namespace."

if [ -n "$git_repo" ] && [ "$(git -C "$git_repo" rev-parse --is-shallow-repository 2> /dev/null || true)" = true ]; then
  warn "The git checkout is shallow, so the commit behind the failure may be missing. Set fetch-depth: 0 on actions/checkout."
fi

bin=""
install_error=""
broken=0
if ! install_kubetective; then
  bin=""
  annotate error "The rollout failed and the investigation could not start: $install_error."
fi

{
  printf '## Rollout failed: %s in `%s`\n\n' "$(list_targets "${failed[@]}")" "$namespace"
  [ ${#healthy[@]} -eq 0 ] || printf 'Healthy: %s.\n\n' "$(list_targets "${healthy[@]}")"
  footer
} > "$work/head.md"
cp "$work/head.md" "$work/report.md"
{ printf '%s\n' "$marker"; cat "$work/head.md"; } > "$work/comment.md"

i=0
for t in "${failed[@]}"; do
  i=$((i + 1))
  part="$work/part-$i.md"
  if [ -z "$bin" ]; then
    broken=1
    printf 'The investigation of `%s` could not start: %s.\n' "$t" "$install_error" > "$part"
  else
    echo "Investigating $t"
    rc=0
    investigate "$t" "$part" || rc=$?
    if [ "$rc" -eq 3 ]; then
      broken=1
      annotate error "The rollout of $t failed and the investigation could not read the target. The report lists what was missing."
    elif [ "$rc" -ne 0 ]; then
      broken=1
      annotate error "The rollout of $t failed and the investigation failed too. Its error is in the job log above."
      # The error text is not scrubbed, so it stays in the job log.
      printf 'The investigation of `%s` failed. The error is in the job log.\n' "$t" > "$part"
    fi
  fi
  { printf '\n---\n\n'; cat "$part"; } >> "$work/report.md"
  # Every failed target gets the same share of the comment.
  { printf '\n---\n\n'; truncate_md "$((50000 / ${#failed[@]}))" "$part"; } >> "$work/comment.md"
done

set_output report "$work/report.md"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  truncate_md "$MAX_SUMMARY" "$work/report.md" >> "$GITHUB_STEP_SUMMARY" || warn "Could not write the job summary."
fi
truncate_md "$MAX_COMMENT" "$work/comment.md" > "$work/comment-final.md"
comment_or_warn "$work/comment-final.md" create

if [ "$broken" -ne 0 ]; then
  echo "The rollout failed. At least one investigation did not finish, see the errors above."
else
  echo "The rollout failed. The cause is in the job summary."
fi
exit 1

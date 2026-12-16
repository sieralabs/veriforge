#!/usr/bin/env bash
# End-to-end verification script for the Veriforge GitHub App PR review pipeline.
# Never prints tokens, private keys, or secrets.
set -euo pipefail

APP_SLUG="veriforge"
REPO="veriforgeai/veriforge-app-smoke"
PR_NUMBER="1"
TIMEOUT="180"
POLL_INTERVAL="5"
API_BASE="https://api.github.com"
TOKEN_FILE=""
APP_PRIVATE_KEY_FILE=""
TRIGGER_MODE=""
SKIP_INSTALL_CHECK=0

usage() {
  cat <<'EOF'
Usage: scripts/verify-github-app-pr.sh [OPTIONS]

Verifies end-to-end Veriforge GitHub App PR review delivery:
  1. Checks that the GitHub App exists (GET /apps/<slug>) and is installed on --repo.
  2. Fetches PR head SHA (and optionally triggers a fresh pull_request webhook event).
  3. Polls PR issue comments for the exact Veriforge review marker:
       <!-- veriforge-review:<lowercase-owner/repo>#<pr>@<headSHA> -->
     and fails fast if the failure marker is posted:
       <!-- veriforge-review-failed:<lowercase-owner/repo>#<pr>@<headSHA> -->
  4. Verifies GitHub App attribution (performed_via_github_app), idempotency
     (exactly 1 comment for that head SHA), and that the [View full review](...)
     link (when present) returns HTTP 200.

Options:
  --app-slug SLUG               GitHub App slug (default: veriforge)
  --repo OWNER/REPO             Target repository (default: veriforgeai/veriforge-app-smoke)
  --pr NUMBER                   Pull request number (default: 1)
  --timeout SECONDS             Max seconds to poll for review comment (default: 180)
  --poll-interval SECONDS       Seconds between comment polls (default: 5)
  --token-file PATH             File containing a GitHub token (never printed);
                                falls back to GITHUB_TOKEN env var
  --app-private-key-file PATH   Optional GitHub App RSA private key PEM file for exact
                                per-repo installation verification via App JWT
  --trigger-sync                Push a tiny timestamp commit (.veriforge-smoke-trigger)
                                to the PR branch via Contents API to trigger synchronize
  --trigger-reopen              Close and reopen the PR to trigger reopened
  --skip-install-check          Skip installation verification (useful without org-admin token)
  --api-base URL                GitHub API base URL (default: https://api.github.com)
  -h, --help                    Show this help message and exit
EOF
}

die() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 1
}

die_usage() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 2
}

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

while (($#)); do
  case "$1" in
    --app-slug)
      [[ $# -ge 2 ]] || die_usage "missing value for --app-slug"
      APP_SLUG="$2"
      shift 2
      ;;
    --repo)
      [[ $# -ge 2 ]] || die_usage "missing value for --repo"
      REPO="$2"
      shift 2
      ;;
    --pr)
      [[ $# -ge 2 ]] || die_usage "missing value for --pr"
      PR_NUMBER="$2"
      shift 2
      ;;
    --timeout)
      [[ $# -ge 2 ]] || die_usage "missing value for --timeout"
      TIMEOUT="$2"
      shift 2
      ;;
    --poll-interval)
      [[ $# -ge 2 ]] || die_usage "missing value for --poll-interval"
      POLL_INTERVAL="$2"
      shift 2
      ;;
    --token-file)
      [[ $# -ge 2 ]] || die_usage "missing value for --token-file"
      TOKEN_FILE="$2"
      shift 2
      ;;
    --app-private-key-file)
      [[ $# -ge 2 ]] || die_usage "missing value for --app-private-key-file"
      APP_PRIVATE_KEY_FILE="$2"
      shift 2
      ;;
    --trigger-sync)
      [[ -z "$TRIGGER_MODE" || "$TRIGGER_MODE" == "sync" ]] || die_usage "--trigger-sync and --trigger-reopen are mutually exclusive"
      TRIGGER_MODE="sync"
      shift
      ;;
    --trigger-reopen)
      [[ -z "$TRIGGER_MODE" || "$TRIGGER_MODE" == "reopen" ]] || die_usage "--trigger-sync and --trigger-reopen are mutually exclusive"
      TRIGGER_MODE="reopen"
      shift
      ;;
    --skip-install-check)
      SKIP_INSTALL_CHECK=1
      shift
      ;;
    --api-base)
      [[ $# -ge 2 ]] || die_usage "missing value for --api-base"
      API_BASE="${2%/}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die_usage "unknown option: $1 (use --help for usage)"
      ;;
  esac
done

# Validate inputs.
[[ "$APP_SLUG" =~ ^[A-Za-z0-9-]+$ ]] || die_usage "invalid --app-slug: $APP_SLUG"
[[ "$REPO" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]] || die_usage "invalid --repo (expected owner/repo): $REPO"
OWNER="${REPO%%/*}"
REPO_NAME="${REPO#*/}"
if [[ "$OWNER" == "." || "$OWNER" == ".." || "$REPO_NAME" == "." || "$REPO_NAME" == ".." ]]; then
  die_usage "invalid --repo (dot segments not allowed): $REPO"
fi
[[ "$PR_NUMBER" =~ ^[1-9][0-9]*$ ]] || die_usage "invalid --pr (expected positive integer): $PR_NUMBER"
[[ "$TIMEOUT" =~ ^[0-9]+$ ]] || die_usage "invalid --timeout (expected non-negative integer): $TIMEOUT"
[[ "$POLL_INTERVAL" =~ ^[1-9][0-9]*$ ]] || die_usage "invalid --poll-interval (expected positive integer): $POLL_INTERVAL"
[[ "$API_BASE" =~ ^https://[^[:space:]/?#@]+(:[0-9]+)?(/[^[:space:]?#]*)?$ ]] || [[ "$API_BASE" =~ ^http://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?(/[^[:space:]?#]*)?$ ]] || die_usage "invalid --api-base: must be https:// (or loopback http:// without userinfo/query/fragment): $API_BASE"

require_cmd curl
require_cmd jq

if [[ -n "$APP_PRIVATE_KEY_FILE" ]]; then
  [[ -r "$APP_PRIVATE_KEY_FILE" ]] || die_usage "cannot read --app-private-key-file: $APP_PRIVATE_KEY_FILE"
  require_cmd openssl
fi

CANONICAL_REPO="$(printf '%s' "$REPO" | tr '[:upper:]' '[:lower:]')"

# Create private temporary directory for response bodies and curl auth configs.
TMP_DIR="$(mktemp -d)"
chmod 700 "$TMP_DIR"
cleanup() {
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT INT TERM

AUTH_CFG=""
HAS_TOKEN=0

load_token() {
  local raw_token=""
  if [[ -n "$TOKEN_FILE" ]]; then
    [[ -r "$TOKEN_FILE" ]] || die_usage "cannot read --token-file: $TOKEN_FILE"
    raw_token="$(tr -d '\r\n' < "$TOKEN_FILE")"
    [[ -n "$raw_token" ]] || die_usage "token file is empty: $TOKEN_FILE"
  elif [[ -n "${GITHUB_TOKEN:-}" ]]; then
    raw_token="$(printf '%s' "$GITHUB_TOKEN" | tr -d '\r\n')"
  fi

  if [[ -n "$raw_token" ]]; then
    if [[ "$raw_token" == *'"'* || "$raw_token" == *'\'* ]]; then
      die_usage "GitHub token contains unsupported quote or backslash characters"
    fi
    AUTH_CFG="$TMP_DIR/auth.curl"
    (
      umask 077
      printf 'header = "Authorization: Bearer %s"\n' "$raw_token" > "$AUTH_CFG"
    )
    HAS_TOKEN=1
  fi
  unset raw_token
}

load_token

if [[ -n "$TRIGGER_MODE" && "$HAS_TOKEN" -eq 0 ]]; then
  die_usage "--trigger-${TRIGGER_MODE} requires a GitHub token via --token-file or GITHUB_TOKEN"
fi

# Perform a GitHub REST API request. Sets LAST_HTTP_STATUS and writes body to LAST_BODY_FILE.
LAST_HTTP_STATUS=""
LAST_BODY_FILE="$TMP_DIR/resp_body.json"
LAST_HDR_FILE="$TMP_DIR/resp_headers.txt"

gh_request() {
  local method="$1"
  local path="$2"
  local auth_file="${3:-$AUTH_CFG}"
  local data_file="${4:-}"
  local url="${API_BASE}${path}"

  local -a args=(
    -sS
    --connect-timeout 10
    --max-time 30
    -X "$method"
    -H "Accept: application/vnd.github+json"
    -H "X-GitHub-Api-Version: 2022-11-28"
    -H "User-Agent: veriforge-github-app-verify"
    -D "$LAST_HDR_FILE"
    -o "$LAST_BODY_FILE"
    -w '%{http_code}'
  )

  if [[ -n "$auth_file" ]]; then
    args+=(-K "$auth_file")
  fi

  if [[ -n "$data_file" ]]; then
    args+=(-H "Content-Type: application/json" --data-binary "@$data_file")
  fi

  LAST_HTTP_STATUS="$(curl "${args[@]}" "$url")" || die "network error calling ${method} ${path}"
}

gh_error_message() {
  jq -r '.message // empty' "$LAST_BODY_FILE" 2>/dev/null || true
}

base64url_encode() {
  openssl base64 -A | tr '+/' '-_' | tr -d '='
}

mint_app_jwt_config() {
  local app_id="$1"
  local key_file="$2"
  local out_cfg="$3"

  local now iat exp header payload signing_input sig jwt
  now="$(date +%s)"
  iat=$((now - 60))
  exp=$((now + 540))

  header="$(printf '{"alg":"RS256","typ":"JWT"}' | base64url_encode)"
  payload="$(printf '{"iat":%d,"exp":%d,"iss":"%s"}' "$iat" "$exp" "$app_id" | base64url_encode)"
  signing_input="${header}.${payload}"
  sig="$(printf '%s' "$signing_input" | openssl dgst -sha256 -sign "$key_file" | base64url_encode)"
  jwt="${signing_input}.${sig}"

  (
    umask 077
    printf 'header = "Authorization: Bearer %s"\n' "$jwt" > "$out_cfg"
  )
  unset jwt sig signing_input
}

printf '=== Veriforge GitHub App PR Verification ===\n'
printf 'App slug : %s\n' "$APP_SLUG"
printf 'Repo     : %s\n' "$REPO"
printf 'PR       : #%s\n' "$PR_NUMBER"

# 1. Verify GitHub App exists via GET /apps/<slug>.
gh_request GET "/apps/${APP_SLUG}"
if [[ "$LAST_HTTP_STATUS" == "404" ]]; then
  die "GitHub App '${APP_SLUG}' does not exist (HTTP 404 from GET /apps/${APP_SLUG})"
elif [[ "$LAST_HTTP_STATUS" != "200" ]]; then
  err_msg="$(gh_error_message)"
  die "failed to query GitHub App '${APP_SLUG}' (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg})"
fi

APP_ID="$(jq -r '.id // empty' "$LAST_BODY_FILE")"
APP_ACTUAL_SLUG="$(jq -r '.slug // empty' "$LAST_BODY_FILE")"
APP_NAME="$(jq -r '.name // empty' "$LAST_BODY_FILE")"
APP_HTML_URL="$(jq -r '.html_url // empty' "$LAST_BODY_FILE")"
[[ "$APP_ID" =~ ^[0-9]+$ ]] || die "unexpected response from GET /apps/${APP_SLUG}: missing numeric id"

printf '[OK] GitHub App found: %s (slug=%s, id=%s, url=%s)\n' "$APP_NAME" "$APP_ACTUAL_SLUG" "$APP_ID" "$APP_HTML_URL"

# 2. Verify GitHub App installation on --repo.
if [[ "$SKIP_INSTALL_CHECK" -eq 1 ]]; then
  printf '[SKIP] Installation check skipped (--skip-install-check)\n'
elif [[ -n "$APP_PRIVATE_KEY_FILE" ]]; then
  JWT_CFG="$TMP_DIR/jwt.curl"
  mint_app_jwt_config "$APP_ID" "$APP_PRIVATE_KEY_FILE" "$JWT_CFG"
  gh_request GET "/repos/${OWNER}/${REPO_NAME}/installation" "$JWT_CFG"
  rm -f "$JWT_CFG"
  if [[ "$LAST_HTTP_STATUS" == "404" ]]; then
    die "GitHub App '${APP_ACTUAL_SLUG}' (id=${APP_ID}) is NOT installed on ${REPO} (HTTP 404)"
  elif [[ "$LAST_HTTP_STATUS" != "200" ]]; then
    err_msg="$(gh_error_message)"
    die "failed to verify installation on ${REPO} via App JWT (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg})"
  fi
  INST_ID="$(jq -r '.id // empty' "$LAST_BODY_FILE")"
  INST_SUSPENDED="$(jq -r '.suspended_at // empty' "$LAST_BODY_FILE")"
  INST_SELECTION="$(jq -r '.repository_selection // "unknown"' "$LAST_BODY_FILE")"
  [[ -z "$INST_SUSPENDED" ]] || die "GitHub App '${APP_ACTUAL_SLUG}' installation #${INST_ID} on ${REPO} is suspended (${INST_SUSPENDED})"
  printf '[OK] GitHub App installed on %s (installation_id=%s, repository_selection=%s)\n' "$REPO" "$INST_ID" "$INST_SELECTION"
else
  if [[ "$HAS_TOKEN" -eq 0 ]]; then
    die "cannot verify installation on ${REPO} without --token-file, GITHUB_TOKEN, or --app-private-key-file (or pass --skip-install-check)"
  fi

  FOUND_INST_JSON=""
  PAGE=1
  while ((PAGE <= 20)); do
    gh_request GET "/orgs/${OWNER}/installations?per_page=100&page=${PAGE}"
    if [[ "$LAST_HTTP_STATUS" == "404" ]]; then
      gh_request GET "/users/${OWNER}"
      OWNER_TYPE="$(jq -r '.type // "unknown"' "$LAST_BODY_FILE" 2>/dev/null || echo "unknown")"
      if [[ "$OWNER_TYPE" == "User" ]]; then
        die "owner '${OWNER}' is a personal User account; GET /orgs/${OWNER}/installations only applies to organizations. Pass --app-private-key-file for exact repo installation checks or --skip-install-check."
      fi
      die "organization '${OWNER}' not found or installations endpoint unavailable (HTTP 404)"
    elif [[ "$LAST_HTTP_STATUS" == "401" || "$LAST_HTTP_STATUS" == "403" ]]; then
      err_msg="$(gh_error_message)"
      die "cannot list installations for org '${OWNER}' (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg}); ensure token has admin:org scope or pass --app-private-key-file"
    elif [[ "$LAST_HTTP_STATUS" != "200" ]]; then
      err_msg="$(gh_error_message)"
      die "failed to list installations for org '${OWNER}' (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg})"
    fi

    MATCH="$(jq -c --argjson app_id "$APP_ID" --arg slug "$APP_ACTUAL_SLUG" \
      '.installations[]? | select(.app_id == $app_id or .app_slug == $slug)' "$LAST_BODY_FILE" | head -n 1 || true)"
    if [[ -n "$MATCH" ]]; then
      FOUND_INST_JSON="$MATCH"
      break
    fi

    COUNT="$(jq '.installations | length' "$LAST_BODY_FILE")"
    if ((COUNT < 100)); then
      break
    fi
    PAGE=$((PAGE + 1))
  done

  if [[ -z "$FOUND_INST_JSON" ]]; then
    die "GitHub App '${APP_ACTUAL_SLUG}' (id=${APP_ID}) is NOT installed on organization '${OWNER}'"
  fi

  INST_ID="$(printf '%s' "$FOUND_INST_JSON" | jq -r '.id // empty')"
  INST_SUSPENDED="$(printf '%s' "$FOUND_INST_JSON" | jq -r '.suspended_at // empty')"
  INST_SELECTION="$(printf '%s' "$FOUND_INST_JSON" | jq -r '.repository_selection // "unknown"' )"
  [[ -z "$INST_SUSPENDED" ]] || die "GitHub App '${APP_ACTUAL_SLUG}' installation #${INST_ID} on '${OWNER}' is suspended (${INST_SUSPENDED})"

  if [[ "$INST_SELECTION" == "all" ]]; then
    printf '[OK] GitHub App installed on org %s (installation_id=%s, repository_selection=all -> covers %s)\n' "$OWNER" "$INST_ID" "$REPO"
  else
    printf '[OK] GitHub App installed on org %s (installation_id=%s, repository_selection=%s; note: pass --app-private-key-file to verify per-repo selection for %s)\n' \
      "$OWNER" "$INST_ID" "$INST_SELECTION" "$REPO"
  fi
fi

# 3. Fetch PR metadata.
fetch_pr_metadata() {
  gh_request GET "/repos/${OWNER}/${REPO_NAME}/pulls/${PR_NUMBER}"
  if [[ "$LAST_HTTP_STATUS" == "404" ]]; then
    die "PR #${PR_NUMBER} not found in ${REPO} (HTTP 404)"
  elif [[ "$LAST_HTTP_STATUS" != "200" ]]; then
    err_msg="$(gh_error_message)"
    die "failed to fetch PR #${PR_NUMBER} in ${REPO} (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg})"
  fi

  PR_STATE="$(jq -r '.state // empty' "$LAST_BODY_FILE")"
  PR_DRAFT="$(jq -r '.draft // false' "$LAST_BODY_FILE")"
  PR_HTML_URL="$(jq -r '.html_url // empty' "$LAST_BODY_FILE")"
  PR_HEAD_SHA="$(jq -r '.head.sha // empty' "$LAST_BODY_FILE" | tr '[:upper:]' '[:lower:]')"
  PR_HEAD_REF="$(jq -r '.head.ref // empty' "$LAST_BODY_FILE")"
  PR_HEAD_REPO="$(jq -r '.head.repo.full_name // empty' "$LAST_BODY_FILE")"
  PR_BASE_PRIVATE="$(jq -r '.base.repo.private // false' "$LAST_BODY_FILE")"
  PR_AUTHOR_LOGIN="$(jq -r '.user.login // empty' "$LAST_BODY_FILE")"
  PR_AUTHOR_TYPE="$(jq -r '.user.type // empty' "$LAST_BODY_FILE")"

  [[ "$PR_HEAD_SHA" =~ ^[0-9a-f]{40}$ ]] || die "PR #${PR_NUMBER} has invalid head SHA: ${PR_HEAD_SHA}"
}

fetch_pr_metadata
printf '[OK] PR #%s fetched: %s (state=%s, draft=%s, author=%s [%s], head=%s)\n' \
  "$PR_NUMBER" "$PR_HTML_URL" "$PR_STATE" "$PR_DRAFT" "$PR_AUTHOR_LOGIN" "$PR_AUTHOR_TYPE" "$PR_HEAD_SHA"

if [[ "$PR_DRAFT" == "true" ]]; then
  die "PR #${PR_NUMBER} is a draft; Veriforge skips draft PRs for opened/reopened/synchronize events"
fi

# 4. Optional webhook trigger.
if [[ "$TRIGGER_MODE" == "sync" ]]; then
  [[ "$PR_STATE" == "open" ]] || die "--trigger-sync requires an open PR (current state: ${PR_STATE})"
  [[ -n "$PR_HEAD_REPO" && -n "$PR_HEAD_REF" ]] || die "cannot determine PR head repository/branch for --trigger-sync"

  TRIGGER_PATH=".veriforge-smoke-trigger"
  HEAD_OWNER="${PR_HEAD_REPO%%/*}"
  HEAD_REPO_NAME="${PR_HEAD_REPO#*/}"

  ENCODED_HEAD_REF="$(jq -rn --arg ref "$PR_HEAD_REF" '$ref | @uri')"
  gh_request GET "/repos/${HEAD_OWNER}/${HEAD_REPO_NAME}/contents/${TRIGGER_PATH}?ref=${ENCODED_HEAD_REF}"
  EXISTING_BLOB_SHA=""
  if [[ "$LAST_HTTP_STATUS" == "200" ]]; then
    EXISTING_BLOB_SHA="$(jq -r '.sha // empty' "$LAST_BODY_FILE")"
  elif [[ "$LAST_HTTP_STATUS" != "404" ]]; then
    err_msg="$(gh_error_message)"
    die "failed to inspect ${TRIGGER_PATH} on ${PR_HEAD_REPO}@${PR_HEAD_REF} (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg})"
  fi

  NOW_UTC="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  CONTENT_B64="$(printf '# Veriforge GitHub App smoke test trigger\n# Updated: %s\n' "$NOW_UTC" | base64 | tr -d '\r\n')"
  PAYLOAD_FILE="$TMP_DIR/sync_payload.json"
  jq -n \
    --arg msg "chore(smoke): trigger pull_request synchronize (${NOW_UTC})" \
    --arg content "$CONTENT_B64" \
    --arg branch "$PR_HEAD_REF" \
    --arg sha "$EXISTING_BLOB_SHA" \
    '{message: $msg, content: $content, branch: $branch} + (if $sha != "" then {sha: $sha} else {} end)' \
    > "$PAYLOAD_FILE"

  gh_request PUT "/repos/${HEAD_OWNER}/${HEAD_REPO_NAME}/contents/${TRIGGER_PATH}" "$AUTH_CFG" "$PAYLOAD_FILE"
  if [[ "$LAST_HTTP_STATUS" != "200" && "$LAST_HTTP_STATUS" != "201" ]]; then
    err_msg="$(gh_error_message)"
    die "failed to push synchronize trigger commit to ${PR_HEAD_REPO}@${PR_HEAD_REF} (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg})"
  fi

  NEW_SHA="$(jq -r '.commit.sha // empty' "$LAST_BODY_FILE" | tr '[:upper:]' '[:lower:]')"
  [[ "$NEW_SHA" =~ ^[0-9a-f]{40}$ ]] || die "synchronize trigger commit did not return a valid SHA"
  printf '[OK] Triggered synchronize commit %s on %s@%s\n' "$NEW_SHA" "$PR_HEAD_REPO" "$PR_HEAD_REF"

  # Wait briefly for PR metadata head.sha to reflect the new commit.
  SYNC_DEADLINE=$(($(date +%s) + 15))
  while true; do
    fetch_pr_metadata
    if [[ "$PR_HEAD_SHA" == "$NEW_SHA" ]]; then
      break
    fi
    if (($(date +%s) >= SYNC_DEADLINE)); then
      printf '[WARN] PR head.sha (%s) has not updated to %s yet; polling for %s\n' "$PR_HEAD_SHA" "$NEW_SHA" "$NEW_SHA" >&2
      PR_HEAD_SHA="$NEW_SHA"
      break
    fi
    sleep 1
  done
elif [[ "$TRIGGER_MODE" == "reopen" ]]; then
  PATCH_FILE="$TMP_DIR/reopen_payload.json"
  if [[ "$PR_STATE" == "open" ]]; then
    printf '{"state":"closed"}\n' > "$PATCH_FILE"
    gh_request PATCH "/repos/${OWNER}/${REPO_NAME}/pulls/${PR_NUMBER}" "$AUTH_CFG" "$PATCH_FILE"
    if [[ "$LAST_HTTP_STATUS" != "200" ]]; then
      err_msg="$(gh_error_message)"
      die "failed to close PR #${PR_NUMBER} before reopen (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg})"
    fi
    sleep 2
  fi

  printf '{"state":"open"}\n' > "$PATCH_FILE"
  gh_request PATCH "/repos/${OWNER}/${REPO_NAME}/pulls/${PR_NUMBER}" "$AUTH_CFG" "$PATCH_FILE"
  if [[ "$LAST_HTTP_STATUS" != "200" ]]; then
    err_msg="$(gh_error_message)"
    die "failed to reopen PR #${PR_NUMBER} (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg})"
  fi
  fetch_pr_metadata
  printf '[OK] Reopened PR #%s (head=%s)\n' "$PR_NUMBER" "$PR_HEAD_SHA"
fi

# 5. Poll PR issue comments for exact review or failure marker.
SUCCESS_MARKER="<!-- veriforge-review:${CANONICAL_REPO}#${PR_NUMBER}@${PR_HEAD_SHA} -->"
FAILURE_MARKER="<!-- veriforge-review-failed:${CANONICAL_REPO}#${PR_NUMBER}@${PR_HEAD_SHA} -->"

printf 'Polling PR #%s comments for marker: %s (timeout=%ss, interval=%ss)\n' \
  "$PR_NUMBER" "$SUCCESS_MARKER" "$TIMEOUT" "$POLL_INTERVAL"

ALL_COMMENTS_FILE="$TMP_DIR/all_comments.json"

fetch_all_pr_comments() {
  local page=1
  local page_file="$TMP_DIR/comments_page.json"
  printf '[]\n' > "$ALL_COMMENTS_FILE"

  while ((page <= 50)); do
    gh_request GET "/repos/${OWNER}/${REPO_NAME}/issues/${PR_NUMBER}/comments?per_page=100&page=${page}"
    if [[ "$LAST_HTTP_STATUS" != "200" ]]; then
      err_msg="$(gh_error_message)"
      die "failed to list PR #${PR_NUMBER} comments page ${page} (HTTP ${LAST_HTTP_STATUS}${err_msg:+: $err_msg})"
    fi
    cp "$LAST_BODY_FILE" "$page_file"
    jq -s '.[0] + .[1]' "$ALL_COMMENTS_FILE" "$page_file" > "$ALL_COMMENTS_FILE.next"
    mv "$ALL_COMMENTS_FILE.next" "$ALL_COMMENTS_FILE"

    local count
    count="$(jq 'length' "$page_file")"
    if ((count < 100)); then
      break
    fi
    page=$((page + 1))
  done
}

START_TS="$(date +%s)"
DEADLINE_TS=$((START_TS + TIMEOUT))
MATCHED_COMMENT_JSON=""
WARNED_SPOOF=0

while true; do
  fetch_all_pr_comments

  EVAL_JSON="$(jq -c \
    --arg success_marker "$SUCCESS_MARKER" \
    --arg failure_marker "$FAILURE_MARKER" \
    --argjson app_id "$APP_ID" \
    --arg app_slug "$APP_ACTUAL_SLUG" '
    def is_app:
      (.performed_via_github_app != null) and
      ((.performed_via_github_app.id == $app_id) or (.performed_via_github_app.slug == $app_slug));
    {
      total: length,
      app_success: [ .[] | select(is_app and ((.body // "") | contains($success_marker))) ],
      app_failure: [ .[] | select(is_app and ((.body // "") | contains($failure_marker))) ],
      unattributed_markers: [ .[] | select((is_app | not) and (((.body // "") | contains($success_marker)) or ((.body // "") | contains($failure_marker)))) ]
    }
  ' "$ALL_COMMENTS_FILE")"

  TOTAL_COMMENTS="$(printf '%s' "$EVAL_JSON" | jq '.total')"
  APP_SUCCESS_COUNT="$(printf '%s' "$EVAL_JSON" | jq '.app_success | length')"
  APP_FAILURE_COUNT="$(printf '%s' "$EVAL_JSON" | jq '.app_failure | length')"
  UNATTRIBUTED_COUNT="$(printf '%s' "$EVAL_JSON" | jq '.unattributed_markers | length')"

  if ((UNATTRIBUTED_COUNT > 0 && WARNED_SPOOF == 0)); then
    printf '[WARN] Ignoring %d comment(s) with Veriforge marker not attributed to app %s (id=%s)\n' \
      "$UNATTRIBUTED_COUNT" "$APP_ACTUAL_SLUG" "$APP_ID" >&2
    WARNED_SPOOF=1
  fi

  if ((APP_SUCCESS_COUNT > 1)); then
    URLS="$(printf '%s' "$EVAL_JSON" | jq -r '[.app_success[].html_url] | join(", ")')"
    die "idempotency check failed: expected exactly 1 app-attributed review comment for ${PR_HEAD_SHA}, found ${APP_SUCCESS_COUNT} (${URLS})"
  fi

  if ((APP_SUCCESS_COUNT == 1)); then
    MATCHED_COMMENT_JSON="$(printf '%s' "$EVAL_JSON" | jq -c '.app_success[0]')"
    break
  fi

  if ((APP_FAILURE_COUNT > 0)); then
    FAIL_URL="$(printf '%s' "$EVAL_JSON" | jq -r '.app_failure[-1].html_url // "unknown"')"
    FAIL_APP_SLUG="$(printf '%s' "$EVAL_JSON" | jq -r '.app_failure[-1].performed_via_github_app.slug // "unknown"')"
    FAIL_APP_ID="$(printf '%s' "$EVAL_JSON" | jq -r '.app_failure[-1].performed_via_github_app.id // "unknown"')"
    FAIL_SNIPPET="$(printf '%s' "$EVAL_JSON" | jq -r '.app_failure[-1].body // ""' | head -n 12)"
    printf '[FAIL] Veriforge posted a review failure comment for head %s!\n' "$PR_HEAD_SHA" >&2
    printf '  Comment URL : %s\n' "$FAIL_URL" >&2
    printf '  App         : slug=%s id=%s\n' "$FAIL_APP_SLUG" "$FAIL_APP_ID" >&2
    printf '  Marker      : %s\n' "$FAILURE_MARKER" >&2
    printf '  Body snippet:\n%s\n' "$FAIL_SNIPPET" >&2
    exit 1
  fi

  NOW_TS="$(date +%s)"
  ELAPSED=$((NOW_TS - START_TS))
  if ((NOW_TS >= DEADLINE_TS)); then
    die "timed out after ${ELAPSED}s waiting for comment marker '${SUCCESS_MARKER}' (inspected ${TOTAL_COMMENTS} PR comment(s))"
  fi

  REMAINING=$((DEADLINE_TS - NOW_TS))
  SLEEP_FOR="$POLL_INTERVAL"
  if ((SLEEP_FOR > REMAINING)); then
    SLEEP_FOR="$REMAINING"
  fi
  printf '  ... waiting (%ds elapsed, %d total PR comments)\n' "$ELAPSED" "$TOTAL_COMMENTS"
  sleep "$SLEEP_FOR"
done

# 6. Verify matched comment attribution, idempotency, and review link.
COMMENT_ID="$(printf '%s' "$MATCHED_COMMENT_JSON" | jq -r '.id')"
COMMENT_URL="$(printf '%s' "$MATCHED_COMMENT_JSON" | jq -r '.html_url')"
COMMENT_USER="$(printf '%s' "$MATCHED_COMMENT_JSON" | jq -r '.user.login // "unknown"')"
COMMENT_APP_ID="$(printf '%s' "$MATCHED_COMMENT_JSON" | jq -r '.performed_via_github_app.id // empty')"
COMMENT_APP_SLUG="$(printf '%s' "$MATCHED_COMMENT_JSON" | jq -r '.performed_via_github_app.slug // empty')"
COMMENT_BODY="$(printf '%s' "$MATCHED_COMMENT_JSON" | jq -r '.body // ""')"

[[ "$COMMENT_APP_ID" == "$APP_ID" ]] || die "comment app ID mismatch: expected ${APP_ID}, got ${COMMENT_APP_ID}"
[[ "$COMMENT_APP_SLUG" == "$APP_ACTUAL_SLUG" ]] || die "comment app slug mismatch: expected ${APP_ACTUAL_SLUG}, got ${COMMENT_APP_SLUG}"

printf '[OK] Found exactly 1 app-attributed review comment (idempotency verified)\n'
printf '     Comment URL : %s (id=%s)\n' "$COMMENT_URL" "$COMMENT_ID"
printf '     Attribution : user=%s, performed_via_github_app.slug=%s, id=%s\n' "$COMMENT_USER" "$COMMENT_APP_SLUG" "$COMMENT_APP_ID"

REVIEW_URL="$(printf '%s' "$MATCHED_COMMENT_JSON" | jq -r '
  (.body // "") |
  (try capture("\\[View full review\\]\\((?<url>https?://[^)\\s]+)\\)").url catch "")
')"

if [[ -n "$REVIEW_URL" ]]; then
  if [[ ! "$REVIEW_URL" =~ ^https://[^[:space:]/?#@]+(:[0-9]+)?(/[^[:space:]]*)?$ ]] && [[ ! "$REVIEW_URL" =~ ^http://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?/[^[:space:]]*$ ]]; then
    die "review link has disallowed URL scheme/host: ${REVIEW_URL}"
  fi
  REVIEW_BODY_FILE="$TMP_DIR/review_link_body.out"
  REVIEW_HTTP_STATUS="$(curl -sS -L --proto '=https,http' --proto-redir '=https,http' --connect-timeout 10 --max-time 30 \
    -H "User-Agent: veriforge-github-app-verify" \
    -o "$REVIEW_BODY_FILE" \
    -w '%{http_code}' \
    "$REVIEW_URL")" || die "network error fetching review link: ${REVIEW_URL}"
  if [[ "$REVIEW_HTTP_STATUS" != "200" ]]; then
    die "review link returned HTTP ${REVIEW_HTTP_STATUS} (expected 200): ${REVIEW_URL}"
  fi
  printf '[OK] Public review link returned HTTP 200: %s\n' "$REVIEW_URL"
else
  if [[ "$PR_BASE_PRIVATE" == "true" ]]; then
    printf '[OK] Private repository: [View full review] link omitted as expected\n'
  elif printf '%s' "$COMMENT_BODY" | grep -q 'had no reviewable content'; then
    printf '[OK] No-content comment: [View full review] link omitted as expected\n'
  else
    die "public repository review comment is missing expected [View full review](...) link"
  fi
fi

SUMMARY_LINE="$(printf '%s\n' "$COMMENT_BODY" | grep -E '^(Found \*\*|No issues found|Commit `)' | head -n 2 | awk 'NR>1{printf " | "} {printf "%s", $0} END{if (NR>0) print ""}' || true)"
if [[ -n "$SUMMARY_LINE" ]]; then
  printf '[OK] Review summary: %s\n' "$SUMMARY_LINE"
fi

printf '=== PASS: Veriforge GitHub App PR verification succeeded ===\n'

#!/usr/bin/env bash
# Self-test for scripts/self-host.sh. Uses only temporary files and the
# --dry-run path; never starts Docker or touches real credentials.
set -euo pipefail
umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SELF_HOST="$SCRIPT_DIR/self-host.sh"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  exit 1
}

bash -n "$SELF_HOST" || fail "bash -n failed on self-host.sh"
if command -v shellcheck >/dev/null 2>&1; then
  shellcheck "$SELF_HOST" "$0" || fail "shellcheck failed"
fi

ENV_FILE="$TMP_DIR/.env.selfhost"
DATA_DIR="$TMP_DIR/data"
run_dry() {
  VERIFORGE_SELFHOST_ENV_FILE="$ENV_FILE" \
  VERIFORGE_SELFHOST_DATA_DIR="$DATA_DIR" \
  DASHBOARD_PORT=18088 \
    "$SELF_HOST" --dry-run
}

OUT="$(run_dry)"
[ -f "$ENV_FILE" ] || fail "env file was not created"
[ -d "$DATA_DIR" ] || fail "data directory was not created"
MODE="$(stat -c '%a' "$ENV_FILE" 2>/dev/null || stat -f '%Lp' "$ENV_FILE")"
[ "$MODE" = "600" ] || fail "expected env mode 600, got $MODE"
grep -q '^VERIFORGE_SECURITY_TOKEN=.\{32,\}$' "$ENV_FILE" || fail "security token missing or short"
grep -q '^VERIFORGE_PLATFORM_AUTH_IDENTITIES=\[{"token":".\{32,\}"' "$ENV_FILE" || fail "auth identity missing"
grep -q '^DASHBOARD_PORT=18088$' "$ENV_FILE" || fail "port not recorded"
grep -q '^VERIFORGE_RATE_LIMIT_ALLOWLIST=localhost$' "$ENV_FILE" || fail "allowlist not localhost-only"

# Generated secrets must never appear in script output.
TOKEN="$(sed -n 's/^VERIFORGE_SECURITY_TOKEN=//p' "$ENV_FILE")"
case "$OUT" in
  *"$TOKEN"*) fail "security token leaked into dry-run output" ;;
esac

# Re-running reuses the env file instead of rotating secrets.
run_dry >/dev/null
TOKEN2="$(sed -n 's/^VERIFORGE_SECURITY_TOKEN=//p' "$ENV_FILE")"
[ "$TOKEN" = "$TOKEN2" ] || fail "re-run rotated the security token"

# A partial env file gets its missing required keys appended, existing
# values preserved.
printf 'DASHBOARD_PORT=18089\nVERIFORGE_AI_MODEL_API_KEY=keep-me\n' >"$ENV_FILE"
chmod 600 "$ENV_FILE"
run_dry >/dev/null
grep -q '^VERIFORGE_AI_MODEL_API_KEY=keep-me$' "$ENV_FILE" || fail "existing value was overwritten"
grep -q '^VERIFORGE_SECURITY_TOKEN=.\{32,\}$' "$ENV_FILE" || fail "missing token not appended"

# A partial env file without a trailing newline is not corrupted by appends.
printf 'VERIFORGE_AI_MODEL_API_KEY=keep-me' >"$ENV_FILE"
chmod 600 "$ENV_FILE"
run_dry >/dev/null
grep -q '^VERIFORGE_AI_MODEL_API_KEY=keep-me$' "$ENV_FILE" || fail "last line corrupted by append"
grep -q '^VERIFORGE_SECURITY_TOKEN=.' "$ENV_FILE" || fail "token not appended after newline fix"

# A relative data directory is normalized to an absolute path in the env file.
REL_ENV="$TMP_DIR/rel.env"
(cd "$TMP_DIR" && VERIFORGE_SELFHOST_ENV_FILE="$REL_ENV" \
  VERIFORGE_SELFHOST_DATA_DIR=rel-data DASHBOARD_PORT=18088 \
  "$SELF_HOST" --dry-run >/dev/null)
grep -q "^VERIFORGE_EVAL_DATASET_DIR=$TMP_DIR/rel-data$" "$REL_ENV" \
  || fail "relative data dir was not normalized to absolute"

# Invalid input is rejected.
if DASHBOARD_PORT=not-a-port VERIFORGE_SELFHOST_ENV_FILE="$TMP_DIR/x" \
     VERIFORGE_SELFHOST_DATA_DIR="$TMP_DIR/y" "$SELF_HOST" --dry-run 2>/dev/null; then
  fail "non-numeric DASHBOARD_PORT was accepted"
fi
if "$SELF_HOST" --bogus 2>/dev/null; then
  fail "unknown argument was accepted"
fi

echo "PASS: self-host.sh dry-run, secret handling, and validation"

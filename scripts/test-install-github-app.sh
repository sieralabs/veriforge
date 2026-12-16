#!/usr/bin/env bash
# Self-test for scripts/install-github-app.sh and scripts/github-app-manifest-form.html.
# Uses only temporary files and a local loopback mock HTTP server; never touches
# /root/veriforge/.env or real credentials.
set -euo pipefail
umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
INSTALL_SCRIPT="$SCRIPT_DIR/install-github-app.sh"
MANIFEST_HTML="$SCRIPT_DIR/github-app-manifest-form.html"

TMP_DIR="$(mktemp -d)"
MOCK_PID=""

cleanup() {
  if [[ -n "$MOCK_PID" ]] && kill -0 "$MOCK_PID" 2>/dev/null; then
    kill "$MOCK_PID" 2>/dev/null || true
    wait "$MOCK_PID" 2>/dev/null || true
  fi
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT INT TERM

PASS_COUNT=0
fail() {
  printf 'FAIL: %s\n' "$*" >&2
  exit 1
}
pass() {
  PASS_COUNT=$((PASS_COUNT + 1))
  printf 'PASS: %s\n' "$*"
}

assert_mode_600() {
  local path="$1"
  local mode
  mode="$(stat -c '%a' "$path")"
  [[ "$mode" == "600" ]] || fail "expected mode 600 on $path, got $mode"
}

assert_not_contains() {
  local haystack="$1"
  local needle="$2"
  local label="$3"
  if [[ -n "$needle" && "$haystack" == *"$needle"* ]]; then
    fail "secret leakage detected ($label)"
  fi
}

# 1. Static syntax checks
bash -n "$INSTALL_SCRIPT" || fail "bash -n failed on install-github-app.sh"
bash -n "$0" || fail "bash -n failed on test-install-github-app.sh"
if command -v shellcheck >/dev/null 2>&1; then
  shellcheck "$INSTALL_SCRIPT" "$0" || fail "shellcheck failed"
  pass "bash -n and shellcheck passed"
else
  pass "bash -n passed (shellcheck not installed)"
fi

# 2. Validate manifest HTML form contents
python3 - "$MANIFEST_HTML" <<'PY'
import sys

with open(sys.argv[1], "r", encoding="utf-8") as fh:
    html = fh.read()

required = [
    "https://github.com/organizations/veriforgeai/settings/apps/new",
    "crypto.getRandomValues",
    "https://veriforge.sieralabs.com/v1/webhooks/github-app",
    "https://veriforge.sieralabs.com/",
    '"Veriforge"',
    'pull_requests: "write"',
    'issues: "write"',
    'contents: "read"',
    'metadata: "read"',
    '"pull_request"',
    "scripts/install-github-app.sh --manifest-code",
]
for item in required:
    if item not in html:
        raise SystemExit(f"missing expected text in manifest form HTML: {item}")
PY
pass "github-app-manifest-form.html contains required org URL, CSRF state, manifest, and instructions"

# Generate ephemeral test keys (NOT real secrets)
KEY_2048_PKCS8="$TMP_DIR/key_2048_pkcs8.pem"
KEY_2048_PKCS1="$TMP_DIR/key_2048_pkcs1.pem"
KEY_2048_B64="$TMP_DIR/key_2048.b64"
KEY_1024="$TMP_DIR/key_1024.pem"
KEY_EC="$TMP_DIR/key_ec.pem"
KEY_BAD="$TMP_DIR/key_bad.pem"

openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$KEY_2048_PKCS8" 2>/dev/null
openssl rsa -in "$KEY_2048_PKCS8" -traditional -out "$KEY_2048_PKCS1" 2>/dev/null
base64 -w 0 "$KEY_2048_PKCS1" > "$KEY_2048_B64"
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:1024 -out "$KEY_1024" 2>/dev/null
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out "$KEY_EC" 2>/dev/null
printf 'not a private key\n' > "$KEY_BAD"

PEM_SNIPPET="$(sed -n '3p' "$KEY_2048_PKCS8")"
PEM_B64_SNIPPET="$(head -c 32 "$KEY_2048_B64")"

# 3. Manual mode test on temp .env (preserves other keys, mode 600, backup mode 600, zero leakage)
ENV1="$TMP_DIR/manual.env"
EXISTING_CANARY="existing-unrelated-secret-canary-98765"
cat > "$ENV1" <<EOF
# Existing comment line
DASHBOARD_PORT=8088
UNRELATED_SECRET=${EXISTING_CANARY}
# Commented placeholder should stay commented
# VERIFORGE_GITHUB_APP_ID=old
EOF
chmod 644 "$ENV1"

MANUAL_SECRET="test-manual-webhook-secret-alpha-12345"
SECRET_FILE="$TMP_DIR/manual_secret.txt"
printf '%s\n' "$MANUAL_SECRET" > "$SECRET_FILE"

out="$("$INSTALL_SCRIPT" \
  --app-id 424242 \
  --pem-file "$KEY_2048_PKCS8" \
  --webhook-secret-file "$SECRET_FILE" \
  --env-file "$ENV1" \
  --skip-deploy \
  --skip-ping 2>&1)"

assert_not_contains "$out" "$MANUAL_SECRET" "manual webhook secret"
assert_not_contains "$out" "$PEM_SNIPPET" "manual PEM snippet"
assert_not_contains "$out" "$EXISTING_CANARY" "existing .env canary"
assert_mode_600 "$ENV1"

backups=("${ENV1}".bak-github-app-*)
[[ ${#backups[@]} -eq 1 ]] || fail "expected exactly 1 backup file, found ${#backups[@]}"
assert_mode_600 "${backups[0]}"
grep -q "UNRELATED_SECRET=${EXISTING_CANARY}" "${backups[0]}" || fail "backup missing original content"
! grep -q "^VERIFORGE_GITHUB_APP_ID=" "${backups[0]}" || fail "backup unexpectedly contains new key"

grep -q "^# Existing comment line$" "$ENV1" || fail "comment not preserved"
grep -q "^DASHBOARD_PORT=8088$" "$ENV1" || fail "DASHBOARD_PORT not preserved"
grep -q "^UNRELATED_SECRET=${EXISTING_CANARY}$" "$ENV1" || fail "UNRELATED_SECRET not preserved"
grep -q "^# VERIFORGE_GITHUB_APP_ID=old$" "$ENV1" || fail "commented key was altered"
grep -q "^VERIFORGE_GITHUB_APP_ID=424242$" "$ENV1" || fail "VERIFORGE_GITHUB_APP_ID mismatch"
grep -q "^VERIFORGE_GITHUB_APP_WEBHOOK_SECRET=${MANUAL_SECRET}$" "$ENV1" || fail "VERIFORGE_GITHUB_APP_WEBHOOK_SECRET mismatch"

python3 - "$ENV1" "$KEY_2048_PKCS8" <<'PY'
import base64, sys

env_path, orig_pem_path = sys.argv[1:3]
with open(orig_pem_path, "rb") as fh:
    orig_pem = fh.read()

b64_lines = []
with open(env_path, "r", encoding="utf-8") as fh:
    for line in fh:
        if line.startswith("VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64="):
            b64_lines.append(line.split("=", 1)[1].rstrip("\n"))

assert len(b64_lines) == 1, f"expected 1 B64 line, got {len(b64_lines)}"
assert "\n" not in b64_lines[0] and "\r" not in b64_lines[0] and " " not in b64_lines[0]
assert base64.b64decode(b64_lines[0]) == orig_pem, "decoded PEM does not match input PEM"
PY
pass "manual mode (--pem-file + --webhook-secret-file) updates .env safely with mode 600, backup, and zero leakage"

# 4. Manual mode in-place upsert (--pem-b64-file + --webhook-secret-stdin) with special chars
SPECIAL_SECRET='sec$ret#with spaces!42'
out="$(printf '%s\n' "$SPECIAL_SECRET" | "$INSTALL_SCRIPT" \
  --app-id 999001 \
  --pem-b64-file "$KEY_2048_B64" \
  --webhook-secret-stdin \
  --env-file "$ENV1" \
  --skip-deploy \
  --skip-ping 2>&1)"

assert_not_contains "$out" "$SPECIAL_SECRET" "special webhook secret"
assert_not_contains "$out" "$PEM_B64_SNIPPET" "base64 PEM snippet"
assert_not_contains "$out" "$EXISTING_CANARY" "existing canary on second run"
assert_mode_600 "$ENV1"

[[ "$(grep -c '^VERIFORGE_GITHUB_APP_ID=' "$ENV1")" -eq 1 ]] || fail "duplicate VERIFORGE_GITHUB_APP_ID lines"
[[ "$(grep -c '^VERIFORGE_GITHUB_APP_WEBHOOK_SECRET=' "$ENV1")" -eq 1 ]] || fail "duplicate VERIFORGE_GITHUB_APP_WEBHOOK_SECRET lines"
[[ "$(grep -c '^VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64=' "$ENV1")" -eq 1 ]] || fail "duplicate VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64 lines"
grep -q '^VERIFORGE_GITHUB_APP_ID=999001$' "$ENV1" || fail "in-place app_id update failed"
grep -q "^UNRELATED_SECRET=${EXISTING_CANARY}$" "$ENV1" || fail "UNRELATED_SECRET lost on second update"
pass "manual mode in-place upsert (--pem-b64-file + --webhook-secret-stdin + special chars)"

# 5. Start local mock HTTP server for manifest conversion and webhook ping verification
MOCK_PORT_FILE="$TMP_DIR/mock_port"
MOCK_STATE_FILE="$TMP_DIR/mock_state.json"
MANIFEST_SECRET="manifest-generated-secret-xyz-7777"
MANIFEST_CLIENT_SECRET="manifest-client-secret-never-print-9999"

python3 - "$MOCK_PORT_FILE" "$MOCK_STATE_FILE" "$KEY_2048_PKCS1" "$MANIFEST_SECRET" "$MANIFEST_CLIENT_SECRET" "$SPECIAL_SECRET" <<'PY' &
import hashlib
import hmac
import http.server
import json
import sys

port_file, state_file, pem_path, manifest_secret, client_secret, special_secret = sys.argv[1:7]
with open(pem_path, "r", encoding="utf-8") as fh:
    pem_text = fh.read()

state = {"active_secret": manifest_secret, "manifest_calls": 0, "ping_calls": 0}

class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, format, *args):
        return

    def _send_json(self, code, obj):
        body = json.dumps(obj).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(length) if length > 0 else b""

        if self.path == "/app-manifests/valid-code-123/conversions":
            state["manifest_calls"] += 1
            if self.headers.get("Accept") != "application/vnd.github+json":
                self._send_json(406, {"message": "missing Accept header"})
                return
            self._send_json(201, {
                "id": 778899,
                "slug": "veriforge-test-app",
                "webhook_secret": manifest_secret,
                "client_secret": client_secret,
                "pem": pem_text,
            })
            return

        if self.path == "/app-manifests/expired-code/conversions":
            self._send_json(422, {
                "message": "Manifest code expired",
                "secret_leaker": "do-not-print-this-raw-body-token",
            })
            return

        if self.path in (
            "/v1/webhooks/github-app",
            "/v1/webhooks/github-app-special",
            "/v1/webhooks/fail-open",
            "/v1/webhooks/unconfigured",
            "/v1/webhooks/bad-body",
        ):
            state["ping_calls"] += 1
            if self.path == "/v1/webhooks/unconfigured":
                self._send_json(503, {"error": "github_app_not_configured"})
                return

            secret = special_secret if self.path == "/v1/webhooks/github-app-special" else manifest_secret
            sig = self.headers.get("X-Hub-Signature-256", "")
            expected = "sha256=" + hmac.new(secret.encode("utf-8"), body, hashlib.sha256).hexdigest()

            if self.path == "/v1/webhooks/fail-open":
                self._send_json(200, {"status": "pong"})
                return

            if not hmac.compare_digest(sig, expected):
                self._send_json(401, {"error": "invalid_signature"})
                return

            if self.headers.get("X-GitHub-Event") != "ping":
                self._send_json(400, {"error": "unexpected_event"})
                return

            if self.path == "/v1/webhooks/bad-body":
                self._send_json(200, {"status": "not_pong"})
                return

            self._send_json(200, {"status": "pong"})
            return

        self._send_json(404, {"message": "not found"})

srv = http.server.HTTPServer(("127.0.0.1", 0), Handler)
with open(port_file, "w", encoding="utf-8") as fh:
    fh.write(str(srv.server_address[1]))
srv.serve_forever()
PY
MOCK_PID=$!

for _ in $(seq 1 50); do
  [[ -s "$MOCK_PORT_FILE" ]] && break
  sleep 0.1
done
[[ -s "$MOCK_PORT_FILE" ]] || fail "mock HTTP server failed to start"
MOCK_PORT="$(cat "$MOCK_PORT_FILE")"
MOCK_BASE="http://127.0.0.1:${MOCK_PORT}"

# 6. Verify-only against ENV1 (special-char secret round-trip)
ENV1_SHA_BEFORE="$(sha256sum "$ENV1" | awk '{print $1}')"
out="$("$INSTALL_SCRIPT" \
  --verify-only \
  --env-file "$ENV1" \
  --webhook-url "${MOCK_BASE}/v1/webhooks/github-app-special" 2>&1)"
assert_not_contains "$out" "$SPECIAL_SECRET" "verify-only special secret"
[[ "$out" == *"HTTP 200 (status=pong)"* && "$out" == *"HTTP 401"* ]] || fail "verify-only output missing verification summary"
ENV1_SHA_AFTER="$(sha256sum "$ENV1" | awk '{print $1}')"
[[ "$ENV1_SHA_BEFORE" == "$ENV1_SHA_AFTER" ]] || fail "--verify-only modified .env"
pass "--verify-only reads quoted special-char secret, verifies 200 pong + 401 bad-sig, and does not modify .env"

# 7. Manifest conversion mode + live ping verification
ENV2="$TMP_DIR/manifest.env"
cat > "$ENV2" <<'EOF'
KEEP_ME=still_here
EOF
chmod 600 "$ENV2"

out="$("$INSTALL_SCRIPT" \
  --manifest-code valid-code-123 \
  --github-api-base "$MOCK_BASE" \
  --env-file "$ENV2" \
  --webhook-url "${MOCK_BASE}/v1/webhooks/github-app" \
  --skip-deploy 2>&1)"

assert_not_contains "$out" "$MANIFEST_SECRET" "manifest webhook secret"
assert_not_contains "$out" "$MANIFEST_CLIENT_SECRET" "manifest client secret"
assert_not_contains "$out" "$PEM_B64_SNIPPET" "manifest PEM base64"
assert_mode_600 "$ENV2"
grep -q '^KEEP_ME=still_here$' "$ENV2" || fail "manifest mode did not preserve KEEP_ME"
grep -q '^VERIFORGE_GITHUB_APP_ID=778899$' "$ENV2" || fail "manifest mode app_id mismatch"
grep -q "^VERIFORGE_GITHUB_APP_WEBHOOK_SECRET=${MANIFEST_SECRET}$" "$ENV2" || fail "manifest mode secret mismatch"
backups2=("${ENV2}".bak-github-app-*)
[[ ${#backups2[@]} -eq 1 ]] || fail "manifest mode missing backup"
assert_mode_600 "${backups2[0]}"
pass "manifest conversion mode + ping verification succeeded with mode 600 and zero leakage"

# 8. Manifest conversion error does not leak raw response body
if err_out="$("$INSTALL_SCRIPT" \
  --manifest-code expired-code \
  --github-api-base "$MOCK_BASE" \
  --env-file "$ENV2" \
  --skip-deploy \
  --skip-ping 2>&1)"; then
  fail "expected expired manifest code to fail"
fi
assert_not_contains "$err_out" "do-not-print-this-raw-body-token" "manifest error raw body leak"
[[ "$err_out" == *"HTTP 422"* ]] || fail "expected HTTP 422 in manifest error message"
pass "manifest conversion HTTP 422 rejected cleanly without raw body leak"

# 9. Verify-only negative checks (fail-open, 503, bad body)
if "$INSTALL_SCRIPT" --verify-only --env-file "$ENV2" --webhook-url "${MOCK_BASE}/v1/webhooks/fail-open" >/dev/null 2>&1; then
  fail "--verify-only should fail when endpoint accepts invalid signature"
fi
if "$INSTALL_SCRIPT" --verify-only --env-file "$ENV2" --webhook-url "${MOCK_BASE}/v1/webhooks/unconfigured" >/dev/null 2>&1; then
  fail "--verify-only should fail on HTTP 503"
fi
if "$INSTALL_SCRIPT" --verify-only --env-file "$ENV2" --webhook-url "${MOCK_BASE}/v1/webhooks/bad-body" >/dev/null 2>&1; then
  fail "--verify-only should fail when JSON status != pong"
fi
pass "--verify-only rejects fail-open (200 on bad HMAC), 503, and non-pong responses"

# 10. Negative validation tests (invalid app ID, invalid PEM, empty/multiline/CR webhook secrets)
ENV_NEG="$TMP_DIR/neg.env"

for bad_id in "0" "-5" "abc" "123abc"; do
  if "$INSTALL_SCRIPT" \
    --app-id "$bad_id" \
    --pem-file "$KEY_2048_PKCS8" \
    --webhook-secret-file "$SECRET_FILE" \
    --env-file "$ENV_NEG" \
    --skip-deploy \
    --skip-ping >/dev/null 2>&1; then
    fail "invalid app_id '$bad_id' should have been rejected"
  fi
done
pass "invalid app IDs (0, -5, abc, 123abc) rejected cleanly"

for bad_pem in "$KEY_BAD" "$KEY_EC" "$KEY_1024"; do
  if "$INSTALL_SCRIPT" \
    --app-id 12345 \
    --pem-file "$bad_pem" \
    --webhook-secret-file "$SECRET_FILE" \
    --env-file "$ENV_NEG" \
    --skip-deploy \
    --skip-ping >/dev/null 2>&1; then
    fail "invalid PEM '$bad_pem' should have been rejected"
  fi
done

BAD_B64="$TMP_DIR/bad.b64"
printf '!!!not-valid-base64!!!\n' > "$BAD_B64"
if "$INSTALL_SCRIPT" \
  --app-id 12345 \
  --pem-b64-file "$BAD_B64" \
  --webhook-secret-file "$SECRET_FILE" \
  --env-file "$ENV_NEG" \
  --skip-deploy \
  --skip-ping >/dev/null 2>&1; then
  fail "invalid base64 PEM file should have been rejected"
fi
pass "invalid PEMs (garbage, EC key, 1024-bit RSA, invalid base64) rejected cleanly"

EMPTY_SECRET="$TMP_DIR/empty_secret.txt"
SPACE_SECRET="$TMP_DIR/space_secret.txt"
MULTILINE_SECRET="$TMP_DIR/multiline_secret.txt"
CR_SECRET="$TMP_DIR/cr_secret.txt"
: > "$EMPTY_SECRET"
printf '   \n' > "$SPACE_SECRET"
printf 'line1-secret-canary\nline2-secret-canary\n' > "$MULTILINE_SECRET"
printf 'secret-with-cr\r\n' > "$CR_SECRET"

for bad_sec in "$EMPTY_SECRET" "$SPACE_SECRET" "$MULTILINE_SECRET" "$CR_SECRET"; do
  if err_out="$("$INSTALL_SCRIPT" \
    --app-id 12345 \
    --pem-file "$KEY_2048_PKCS8" \
    --webhook-secret-file "$bad_sec" \
    --env-file "$ENV_NEG" \
    --skip-deploy \
    --skip-ping 2>&1)"; then
    fail "invalid webhook secret file '$bad_sec' should have been rejected"
  fi
  assert_not_contains "$err_out" "line1-secret-canary" "multiline secret leak on error"
  assert_not_contains "$err_out" "secret-with-cr" "CR secret leak on error"
done

if err_out="$("$INSTALL_SCRIPT" \
  --app-id 12345 \
  --pem-file "$KEY_2048_PKCS8" \
  --webhook-secret $'cli-line1\ncli-line2' \
  --env-file "$ENV_NEG" \
  --skip-deploy \
  --skip-ping 2>&1)"; then
  fail "multiline --webhook-secret CLI value should have been rejected"
fi
assert_not_contains "$err_out" "cli-line1" "CLI multiline secret leak"

[[ ! -e "$ENV_NEG" ]] || fail "negative tests should not have created $ENV_NEG"
pass "empty, whitespace-only, multiline, and CR webhook secrets rejected cleanly with zero leakage"

printf '\nALL %d TESTS PASSED.\n' "$PASS_COUNT"

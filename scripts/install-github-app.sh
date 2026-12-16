#!/usr/bin/env bash
# Configure, deploy, and verify the Veriforge installable GitHub App.
# Zero-secret-leakage: never prints secrets, PEMs, or .env lines, and never
# passes secret values as subprocess command-line arguments.
set -euo pipefail
umask 077

usage() {
  cat <<'EOF'
Usage:
  Manifest conversion mode:
    scripts/install-github-app.sh --manifest-code <CODE> [options]

  Manual credentials mode:
    scripts/install-github-app.sh --app-id <NUMERIC_ID> \
      (--pem-file <PATH> | --pem-b64-file <PATH>) \
      [--webhook-secret-file <PATH> | --webhook-secret-stdin | --webhook-secret <VAL>] \
      [options]

  Verify-only mode:
    scripts/install-github-app.sh --verify-only [options]

Options:
  --manifest-code <CODE>         One-time GitHub App manifest conversion code
  --github-api-base <URL>        GitHub API base URL (default: https://api.github.com)
  --app-id <NUMERIC_ID>          Numeric GitHub App ID (> 0)
  --pem-file <PATH>              Path to RSA private key PEM file
  --pem-b64-file <PATH>          Path to file containing base64-encoded RSA PEM
  --webhook-secret-file <PATH>   Path to file containing webhook secret
  --webhook-secret-stdin         Read webhook secret from standard input
  --webhook-secret <VAL>         Webhook secret value (prefer file/stdin/prompt)
  --verify-only                  Verify live webhook ping using existing --env-file
  --env-file <PATH>              Target .env file (default: /root/veriforge/.env)
  --repo-dir <PATH>              Staging repo dir (default: /root/veriforge)
  --webhook-url <URL>            Webhook endpoint URL
                                 (default: https://veriforge.sieralabs.com/v1/webhooks/github-app)
  --skip-deploy                  Update .env only; skip docker compose rebuild/restart
  --skip-ping                    Skip live webhook HMAC ping verification
  --no-public                    Omit docker-compose.public.yml (loopback-only staging)
  -h, --help                     Show this help message
EOF
}

die() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 1
}

die_usage() {
  printf 'ERROR: %s\n' "$*" >&2
  usage >&2
  exit 2
}

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

MANIFEST_CODE=""
GITHUB_API_BASE="https://api.github.com"
APP_ID=""
PEM_FILE=""
PEM_B64_FILE=""
WEBHOOK_SECRET_FILE=""
WEBHOOK_SECRET_STDIN=0
WEBHOOK_SECRET_ARG_SET=0
WEBHOOK_SECRET_ARG=""
VERIFY_ONLY=0
ENV_FILE="/root/veriforge/.env"
REPO_DIR="/root/veriforge"
WEBHOOK_URL="https://veriforge.sieralabs.com/v1/webhooks/github-app"
SKIP_DEPLOY=0
SKIP_PING=0
NO_PUBLIC=0

while (($# > 0)); do
  case "$1" in
    --manifest-code)
      (($# >= 2)) || die_usage "missing value for --manifest-code"
      MANIFEST_CODE="$2"
      shift 2
      ;;
    --github-api-base)
      (($# >= 2)) || die_usage "missing value for --github-api-base"
      GITHUB_API_BASE="$2"
      shift 2
      ;;
    --app-id)
      (($# >= 2)) || die_usage "missing value for --app-id"
      APP_ID="$2"
      shift 2
      ;;
    --pem-file)
      (($# >= 2)) || die_usage "missing value for --pem-file"
      PEM_FILE="$2"
      shift 2
      ;;
    --pem-b64-file)
      (($# >= 2)) || die_usage "missing value for --pem-b64-file"
      PEM_B64_FILE="$2"
      shift 2
      ;;
    --webhook-secret-file)
      (($# >= 2)) || die_usage "missing value for --webhook-secret-file"
      WEBHOOK_SECRET_FILE="$2"
      shift 2
      ;;
    --webhook-secret-stdin)
      WEBHOOK_SECRET_STDIN=1
      shift
      ;;
    --webhook-secret)
      (($# >= 2)) || die_usage "missing value for --webhook-secret"
      WEBHOOK_SECRET_ARG_SET=1
      WEBHOOK_SECRET_ARG="$2"
      shift 2
      ;;
    --verify-only)
      VERIFY_ONLY=1
      shift
      ;;
    --env-file)
      (($# >= 2)) || die_usage "missing value for --env-file"
      ENV_FILE="$2"
      shift 2
      ;;
    --repo-dir)
      (($# >= 2)) || die_usage "missing value for --repo-dir"
      REPO_DIR="$2"
      shift 2
      ;;
    --webhook-url)
      (($# >= 2)) || die_usage "missing value for --webhook-url"
      WEBHOOK_URL="$2"
      shift 2
      ;;
    --skip-deploy)
      SKIP_DEPLOY=1
      shift
      ;;
    --skip-ping)
      SKIP_PING=1
      shift
      ;;
    --no-public)
      NO_PUBLIC=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die_usage "unknown option: $1"
      ;;
  esac
done

require_cmd python3

HAS_MANUAL=0
if [[ -n "$APP_ID" || -n "$PEM_FILE" || -n "$PEM_B64_FILE" || -n "$WEBHOOK_SECRET_FILE" || "$WEBHOOK_SECRET_STDIN" -eq 1 || "$WEBHOOK_SECRET_ARG_SET" -eq 1 ]]; then
  HAS_MANUAL=1
fi

MODE=""
if [[ "$VERIFY_ONLY" -eq 1 ]]; then
  [[ -z "$MANIFEST_CODE" && "$HAS_MANUAL" -eq 0 ]] || die_usage "--verify-only cannot be combined with credential or manifest flags"
  [[ "$SKIP_PING" -eq 0 ]] || die_usage "--verify-only cannot be combined with --skip-ping"
  MODE="verify"
elif [[ -n "$MANIFEST_CODE" ]]; then
  [[ "$HAS_MANUAL" -eq 0 ]] || die_usage "--manifest-code cannot be combined with manual credential flags"
  MODE="manifest"
elif [[ "$HAS_MANUAL" -eq 1 ]]; then
  MODE="manual"
else
  die_usage "specify one mode: --manifest-code, manual credentials (--app-id + PEM), or --verify-only"
fi

if [[ "$MODE" == "manual" ]]; then
  [[ -n "$APP_ID" ]] || die_usage "manual mode requires --app-id"
  if [[ -n "$PEM_FILE" && -n "$PEM_B64_FILE" ]]; then
    die_usage "specify only one of --pem-file or --pem-b64-file"
  fi
  if [[ -z "$PEM_FILE" && -z "$PEM_B64_FILE" ]]; then
    die_usage "manual mode requires --pem-file or --pem-b64-file"
  fi
  secret_sources=0
  [[ -n "$WEBHOOK_SECRET_FILE" ]] && secret_sources=$((secret_sources + 1))
  [[ "$WEBHOOK_SECRET_STDIN" -eq 1 ]] && secret_sources=$((secret_sources + 1))
  [[ "$WEBHOOK_SECRET_ARG_SET" -eq 1 ]] && secret_sources=$((secret_sources + 1))
  if ((secret_sources > 1)); then
    die_usage "specify at most one of --webhook-secret-file, --webhook-secret-stdin, or --webhook-secret"
  fi
fi

WORK_DIR="$(mktemp -d)"
chmod 700 "$WORK_DIR"
cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT INT TERM

APP_ID_OUT="$WORK_DIR/app_id"
SECRET_OUT="$WORK_DIR/webhook_secret"
PEM_B64_OUT="$WORK_DIR/pem_b64"

if [[ "$MODE" == "manifest" ]]; then
  MANIFEST_CODE_FILE="$WORK_DIR/manifest_code"
  : > "$MANIFEST_CODE_FILE"
  chmod 600 "$MANIFEST_CODE_FILE"
  printf '%s' "$MANIFEST_CODE" > "$MANIFEST_CODE_FILE"
  unset MANIFEST_CODE

  python3 - "$GITHUB_API_BASE" "$MANIFEST_CODE_FILE" "$APP_ID_OUT" "$SECRET_OUT" "$PEM_B64_OUT" <<'PY'
import base64
import ipaddress
import json
import os
import re
import shutil
import subprocess
import sys
import urllib.error
import urllib.parse
import urllib.request

api_base_raw, code_file, app_id_out, secret_out, pem_b64_out = sys.argv[1:6]

def fail(msg):
    sys.stderr.write(f"ERROR: {msg}\n")
    sys.exit(1)

def write_private(path, data_bytes):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        os.write(fd, data_bytes)
    finally:
        os.close(fd)
    os.chmod(path, 0o600)

def validate_api_base(raw):
    s = raw.strip()
    if "?" in s or "#" in s:
        fail("invalid --github-api-base: query and fragment are not allowed")
    u = urllib.parse.urlparse(s)
    if u.username or u.password:
        fail("invalid --github-api-base: userinfo is not allowed")
    if not u.hostname:
        fail("invalid --github-api-base: missing host")
    scheme = u.scheme.lower()
    if scheme == "https":
        pass
    elif scheme == "http":
        host = u.hostname.lower()
        is_loopback = host == "localhost"
        if not is_loopback:
            try:
                is_loopback = ipaddress.ip_address(host).is_loopback
            except ValueError:
                is_loopback = False
        if not is_loopback:
            fail("invalid --github-api-base: http is only allowed for loopback hosts")
    else:
        fail("invalid --github-api-base: scheme must be https (or loopback http)")
    return s.rstrip("/")

def validate_rsa_pem(pem_bytes):
    if not pem_bytes or len(pem_bytes) > 65536:
        fail("PEM private key is empty or exceeds 64 KiB")
    try:
        pem_text = pem_bytes.decode("ascii")
    except UnicodeDecodeError:
        fail("PEM private key must be ASCII")
    m = re.search(
        r"-----BEGIN (RSA )?PRIVATE KEY-----\r?\n([A-Za-z0-9+/=\r\n]+)-----END (RSA )?PRIVATE KEY-----",
        pem_text,
    )
    if not m or m.group(1) != m.group(3):
        fail("PEM does not contain a valid RSA/PKCS#8 PRIVATE KEY block")
    openssl_bin = shutil.which("openssl")
    if openssl_bin:
        p1 = subprocess.run(
            [openssl_bin, "rsa", "-passin", "pass:", "-check", "-noout"],
            input=pem_bytes,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            check=False,
        )
        if p1.returncode != 0:
            fail("RSA private key validation failed (openssl rsa -check)")
        p2 = subprocess.run(
            [openssl_bin, "pkey", "-passin", "pass:", "-check", "-noout"],
            input=pem_bytes,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            check=False,
        )
        if p2.returncode != 0:
            fail("private key validation failed (openssl pkey -check)")
        p3 = subprocess.run(
            [openssl_bin, "rsa", "-passin", "pass:", "-text", "-noout"],
            input=pem_bytes,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            check=False,
        )
        if p3.returncode != 0:
            fail("unable to inspect RSA private key size")
        first_line = p3.stdout.decode("ascii", errors="ignore").splitlines()[:1]
        bits_match = re.search(r"\b(\d+)\s+bit\b", first_line[0] if first_line else "")
        if not bits_match or int(bits_match.group(1)) < 2048:
            fail("RSA private key must be at least 2048 bits")
    else:
        b64_body = re.sub(r"\s+", "", m.group(2))
        try:
            der = base64.b64decode(b64_body, validate=True)
        except Exception:
            fail("PEM base64 body is invalid")
        if len(der) < 256 or der[0] != 0x30:
            fail("PEM DER payload is not a valid RSA private key")

api_base = validate_api_base(api_base_raw)
with open(code_file, "r", encoding="utf-8") as fh:
    code = fh.read().strip()

if not code or not re.fullmatch(r"[A-Za-z0-9._-]+", code):
    fail("invalid --manifest-code: must be a non-empty alphanumeric/token string")

endpoint = f"{api_base}/app-manifests/{urllib.parse.quote(code, safe='')}/conversions"
req = urllib.request.Request(
    endpoint,
    data=b"",
    method="POST",
    headers={
        "Accept": "application/vnd.github+json",
        "X-GitHub-Api-Version": "2022-11-28",
        "User-Agent": "veriforge-github-app-installer",
    },
)

try:
    with urllib.request.urlopen(req, timeout=30) as resp:
        status = getattr(resp, "status", resp.getcode())
        raw_body = resp.read(262144)
except urllib.error.HTTPError as exc:
    safe_msg = ""
    try:
        err_json = json.loads(exc.read(16384).decode("utf-8", errors="ignore"))
        if isinstance(err_json, dict) and isinstance(err_json.get("message"), str):
            safe_msg = re.sub(r"[\r\n]+", " ", err_json["message"])[:160]
    except Exception:
        safe_msg = ""
    if safe_msg:
        fail(f"manifest conversion failed (HTTP {exc.code}): {safe_msg}")
    fail(f"manifest conversion failed (HTTP {exc.code})")
except urllib.error.URLError as exc:
    fail(f"manifest conversion request failed: {exc.reason}")

if status not in (200, 201):
    fail(f"manifest conversion returned unexpected HTTP {status}")

try:
    payload = json.loads(raw_body.decode("utf-8"))
except Exception:
    fail("manifest conversion response was not valid JSON")

if not isinstance(payload, dict):
    fail("manifest conversion response must be a JSON object")

raw_id = payload.get("id")
if isinstance(raw_id, bool):
    fail("manifest conversion response has invalid app id")
if isinstance(raw_id, int):
    app_id_str = str(raw_id)
elif isinstance(raw_id, str):
    app_id_str = raw_id.strip()
else:
    fail("manifest conversion response missing numeric app id")

if not re.fullmatch(r"[0-9]+", app_id_str) or int(app_id_str) <= 0 or int(app_id_str) > (1 << 63) - 1:
    fail("manifest conversion response has invalid numeric app id")
app_id_str = str(int(app_id_str))

webhook_secret = payload.get("webhook_secret")
if not isinstance(webhook_secret, str):
    fail("manifest conversion response missing webhook_secret")
if "\n" in webhook_secret or "\r" in webhook_secret or "\x00" in webhook_secret or webhook_secret.strip() == "" or webhook_secret != webhook_secret.strip():
    fail("manifest conversion response has invalid webhook_secret")

pem_str = payload.get("pem")
if not isinstance(pem_str, str) or not pem_str.strip():
    fail("manifest conversion response missing pem private key")
pem_bytes = pem_str.encode("utf-8")
validate_rsa_pem(pem_bytes)
pem_b64 = base64.b64encode(pem_bytes).decode("ascii")

write_private(app_id_out, app_id_str.encode("ascii"))
write_private(secret_out, webhook_secret.encode("utf-8"))
write_private(pem_b64_out, pem_b64.encode("ascii"))

slug = payload.get("slug")
if isinstance(slug, str) and re.fullmatch(r"[A-Za-z0-9._-]+", slug):
    print(f"Manifest converted successfully: app_id={app_id_str} slug={slug}")
else:
    print(f"Manifest converted successfully: app_id={app_id_str}")
PY

elif [[ "$MODE" == "manual" ]]; then
  RAW_SECRET_IN="$WORK_DIR/secret_raw"
  STRIP_TRAILING_LF=0

  if [[ -n "$WEBHOOK_SECRET_FILE" ]]; then
    [[ -f "$WEBHOOK_SECRET_FILE" && -r "$WEBHOOK_SECRET_FILE" ]] || die "cannot read --webhook-secret-file: $WEBHOOK_SECRET_FILE"
    RAW_SECRET_IN="$WEBHOOK_SECRET_FILE"
    STRIP_TRAILING_LF=1
  elif [[ "$WEBHOOK_SECRET_STDIN" -eq 1 ]]; then
    : > "$RAW_SECRET_IN"
    chmod 600 "$RAW_SECRET_IN"
    cat > "$RAW_SECRET_IN"
    STRIP_TRAILING_LF=1
  elif [[ "$WEBHOOK_SECRET_ARG_SET" -eq 1 ]]; then
    : > "$RAW_SECRET_IN"
    chmod 600 "$RAW_SECRET_IN"
    printf '%s' "$WEBHOOK_SECRET_ARG" > "$RAW_SECRET_IN"
    unset WEBHOOK_SECRET_ARG
    STRIP_TRAILING_LF=0
  else
    if [[ ! -t 0 ]]; then
      die "webhook secret not provided and stdin is not interactive; pass --webhook-secret-file or --webhook-secret-stdin"
    fi
    printf 'Enter GitHub App webhook secret (input hidden): ' >&2
    IFS= read -rs prompt_secret
    printf '\n' >&2
    : > "$RAW_SECRET_IN"
    chmod 600 "$RAW_SECRET_IN"
    printf '%s' "$prompt_secret" > "$RAW_SECRET_IN"
    unset prompt_secret
    STRIP_TRAILING_LF=0
  fi

  PEM_SOURCE_MODE="pem"
  PEM_SOURCE_PATH="$PEM_FILE"
  if [[ -n "$PEM_B64_FILE" ]]; then
    PEM_SOURCE_MODE="b64"
    PEM_SOURCE_PATH="$PEM_B64_FILE"
  fi
  [[ -f "$PEM_SOURCE_PATH" && -r "$PEM_SOURCE_PATH" ]] || die "cannot read private key file: $PEM_SOURCE_PATH"

  python3 - "$APP_ID" "$PEM_SOURCE_MODE" "$PEM_SOURCE_PATH" "$RAW_SECRET_IN" "$STRIP_TRAILING_LF" "$APP_ID_OUT" "$SECRET_OUT" "$PEM_B64_OUT" <<'PY'
import base64
import os
import re
import shutil
import subprocess
import sys

(
    raw_app_id,
    pem_mode,
    pem_path,
    secret_path,
    strip_lf_flag,
    app_id_out,
    secret_out,
    pem_b64_out,
) = sys.argv[1:9]

def fail(msg):
    sys.stderr.write(f"ERROR: {msg}\n")
    sys.exit(1)

def write_private(path, data_bytes):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        os.write(fd, data_bytes)
    finally:
        os.close(fd)
    os.chmod(path, 0o600)

app_id_trimmed = raw_app_id.strip()
if not re.fullmatch(r"[0-9]+", app_id_trimmed) or int(app_id_trimmed) <= 0 or int(app_id_trimmed) > (1 << 63) - 1:
    fail("invalid --app-id: must be a positive integer")
app_id_canonical = str(int(app_id_trimmed))

with open(secret_path, "rb") as fh:
    secret_raw = fh.read(65537)
if len(secret_raw) > 65536:
    fail("webhook secret exceeds maximum allowed length")
if strip_lf_flag == "1" and secret_raw.endswith(b"\n"):
    secret_raw = secret_raw[:-1]
try:
    secret_str = secret_raw.decode("utf-8")
except UnicodeDecodeError:
    fail("webhook secret must be valid UTF-8")
if "\n" in secret_str or "\r" in secret_str:
    fail("webhook secret must be single-line (no CR/LF)")
if "\x00" in secret_str or secret_str.strip() == "":
    fail("webhook secret must be non-empty")
if secret_str != secret_str.strip():
    fail("webhook secret must not have leading or trailing whitespace")

with open(pem_path, "rb") as fh:
    raw_key_data = fh.read(131073)
if len(raw_key_data) > 131072:
    fail("private key file exceeds maximum allowed size")

if pem_mode == "b64":
    cleaned = re.sub(rb"[ \t\r\n]+", b"", raw_key_data)
    if not cleaned:
        fail("base64 private key file is empty")
    try:
        pem_bytes = base64.b64decode(cleaned, validate=True)
    except Exception:
        fail("invalid base64 in --pem-b64-file")
else:
    pem_bytes = raw_key_data

if not pem_bytes or len(pem_bytes) > 65536:
    fail("PEM private key is empty or exceeds 64 KiB")
try:
    pem_text = pem_bytes.decode("ascii")
except UnicodeDecodeError:
    fail("PEM private key must be ASCII")

m = re.search(
    r"-----BEGIN (RSA )?PRIVATE KEY-----\r?\n([A-Za-z0-9+/=\r\n]+)-----END (RSA )?PRIVATE KEY-----",
    pem_text,
)
if not m or m.group(1) != m.group(3):
    fail("PEM does not contain a valid RSA/PKCS#8 PRIVATE KEY block")

openssl_bin = shutil.which("openssl")
if openssl_bin:
    p1 = subprocess.run(
        [openssl_bin, "rsa", "-passin", "pass:", "-check", "-noout"],
        input=pem_bytes,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        check=False,
    )
    if p1.returncode != 0:
        fail("RSA private key validation failed (openssl rsa -check)")
    p2 = subprocess.run(
        [openssl_bin, "pkey", "-passin", "pass:", "-check", "-noout"],
        input=pem_bytes,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        check=False,
    )
    if p2.returncode != 0:
        fail("private key validation failed (openssl pkey -check)")
    p3 = subprocess.run(
        [openssl_bin, "rsa", "-passin", "pass:", "-text", "-noout"],
        input=pem_bytes,
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        check=False,
    )
    if p3.returncode != 0:
        fail("unable to inspect RSA private key size")
    first_line = p3.stdout.decode("ascii", errors="ignore").splitlines()[:1]
    bits_match = re.search(r"\b(\d+)\s+bit\b", first_line[0] if first_line else "")
    if not bits_match or int(bits_match.group(1)) < 2048:
        fail("RSA private key must be at least 2048 bits")
else:
    b64_body = re.sub(r"\s+", "", m.group(2))
    try:
        der = base64.b64decode(b64_body, validate=True)
    except Exception:
        fail("PEM base64 body is invalid")
    if len(der) < 256 or der[0] != 0x30:
        fail("PEM DER payload is not a valid RSA private key")

pem_b64 = base64.b64encode(pem_bytes).decode("ascii")
write_private(app_id_out, app_id_canonical.encode("ascii"))
write_private(secret_out, secret_str.encode("utf-8"))
write_private(pem_b64_out, pem_b64.encode("ascii"))
print(f"Validated manual credentials for app_id={app_id_canonical}")
PY
fi

if [[ "$MODE" != "verify" ]]; then
  python3 - "$ENV_FILE" "$APP_ID_OUT" "$SECRET_OUT" "$PEM_B64_OUT" <<'PY'
import os
import re
import secrets
import stat
import sys
import time

env_file, app_id_path, secret_path, pem_b64_path = sys.argv[1:5]

def fail(msg):
    sys.stderr.write(f"ERROR: {msg}\n")
    sys.exit(1)

with open(app_id_path, "r", encoding="ascii") as fh:
    app_id = fh.read()
with open(secret_path, "r", encoding="utf-8") as fh:
    webhook_secret = fh.read()
with open(pem_b64_path, "r", encoding="ascii") as fh:
    pem_b64 = fh.read()

def format_env_value(val):
    if re.fullmatch(r"[A-Za-z0-9._:/+=@-]+", val):
        return val
    if "'" not in val:
        return "'" + val + "'"
    escaped = val.replace("\\", "\\\\").replace('"', '\\"').replace("$", "\\$")
    return '"' + escaped + '"'

updates = {
    "VERIFORGE_GITHUB_APP_ID": app_id,
    "VERIFORGE_GITHUB_APP_WEBHOOK_SECRET": format_env_value(webhook_secret),
    "VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64": pem_b64,
}
key_order = [
    "VERIFORGE_GITHUB_APP_ID",
    "VERIFORGE_GITHUB_APP_WEBHOOK_SECRET",
    "VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64",
]

env_abs = os.path.abspath(env_file)
env_dir = os.path.dirname(env_abs)
if not os.path.isdir(env_dir):
    fail(f"parent directory for --env-file does not exist: {env_dir}")

existing_lines = []
backup_path = None

if os.path.exists(env_abs):
    if not os.path.isfile(env_abs):
        fail(f"--env-file is not a regular file: {env_file}")
    with open(env_abs, "rb") as fh:
        raw_existing = fh.read()

    ts = time.strftime("%Y%m%d-%H%M%S")
    backup_path = f"{env_abs}.bak-github-app-{ts}"
    if os.path.exists(backup_path):
        backup_path = f"{backup_path}-{os.getpid()}-{secrets.token_hex(3)}"

    bfd = os.open(backup_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        os.write(bfd, raw_existing)
        os.fsync(bfd)
    finally:
        os.close(bfd)
    os.chmod(backup_path, 0o600)
    if (os.stat(backup_path).st_mode & 0o777) != 0o600:
        fail(f"failed to enforce mode 0600 on backup file: {backup_path}")

    existing_lines = raw_existing.decode("utf-8").splitlines(keepends=True)

key_pattern = re.compile(
    r"^([ \t]*)(export[ \t]+)?(VERIFORGE_GITHUB_APP_ID|VERIFORGE_GITHUB_APP_WEBHOOK_SECRET|VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64)[ \t]*="
)
seen = set()
new_lines = []

for line in existing_lines:
    m = key_pattern.match(line)
    if not m:
        new_lines.append(line)
        continue
    indent = m.group(1) or ""
    export_prefix = m.group(2) or ""
    key = m.group(3)
    if key in seen:
        # Drop duplicate definitions of managed keys.
        continue
    seen.add(key)
    new_lines.append(f"{indent}{export_prefix}{key}={updates[key]}\n")

missing = [k for k in key_order if k not in seen]
if missing:
    if new_lines and not new_lines[-1].endswith("\n"):
        new_lines[-1] = new_lines[-1] + "\n"
    for k in missing:
        new_lines.append(f"{k}={updates[k]}\n")

output_bytes = "".join(new_lines).encode("utf-8")

tmp_name = f".{os.path.basename(env_abs)}.tmp.{os.getpid()}.{secrets.token_hex(6)}"
tmp_path = os.path.join(env_dir, tmp_name)
tfd = os.open(tmp_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
try:
    os.write(tfd, output_bytes)
    os.fsync(tfd)
    os.close(tfd)
    tfd = -1
    os.chmod(tmp_path, 0o600)
    os.replace(tmp_path, env_abs)
except Exception:
    if tfd >= 0:
        os.close(tfd)
    if os.path.exists(tmp_path):
        try:
            os.unlink(tmp_path)
        except OSError:
            pass
    raise

os.chmod(env_abs, 0o600)
final_mode = stat.S_IMODE(os.stat(env_abs).st_mode)
if final_mode != 0o600:
    fail(f"expected mode 0600 on {env_file}, got {oct(final_mode)}")

if backup_path:
    print(f"Created backup: {backup_path} (mode 0600)")
print(
    f"Updated {env_file} (mode 0600) with "
    "VERIFORGE_GITHUB_APP_ID, VERIFORGE_GITHUB_APP_WEBHOOK_SECRET, VERIFORGE_GITHUB_APP_PRIVATE_KEY_B64"
)
PY

  if [[ "$SKIP_DEPLOY" -eq 0 ]]; then
    require_cmd docker
    [[ -d "$REPO_DIR" ]] || die "--repo-dir does not exist: $REPO_DIR"
    [[ -f "$REPO_DIR/docker-compose.staging.yml" ]] || die "missing $REPO_DIR/docker-compose.staging.yml"

    compose_args=(-f "$REPO_DIR/docker-compose.staging.yml")
    if [[ "$NO_PUBLIC" -eq 0 ]]; then
      [[ -f "$REPO_DIR/docker-compose.public.yml" ]] || die "missing $REPO_DIR/docker-compose.public.yml (use --no-public for loopback-only staging)"
      compose_args+=(-f "$REPO_DIR/docker-compose.public.yml")
    fi

    ENV_ABS="$(python3 -c 'import os, sys; print(os.path.abspath(sys.argv[1]))' "$ENV_FILE")"
    printf 'Deploying platform and dashboard from %s...\n' "$REPO_DIR"
    (
      cd "$REPO_DIR"
      docker compose --env-file "$ENV_ABS" "${compose_args[@]}" up -d --build platform dashboard
    )

    printf 'Waiting up to 90s for platform and dashboard health checks...\n'
    deadline=$((SECONDS + 90))
    last_platform="unknown"
    last_dashboard="unknown"

    while ((SECONDS < deadline)); do
      platform_cid="$(cd "$REPO_DIR" && docker compose --env-file "$ENV_ABS" "${compose_args[@]}" ps -q platform | head -n 1)"
      dashboard_cid="$(cd "$REPO_DIR" && docker compose --env-file "$ENV_ABS" "${compose_args[@]}" ps -q dashboard | head -n 1)"

      if [[ -n "$platform_cid" ]]; then
        last_platform="$(docker inspect --format '{{.State.Status}}:{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$platform_cid" 2>/dev/null || echo 'inspect_failed')"
      else
        last_platform="missing"
      fi

      if [[ -n "$dashboard_cid" ]]; then
        last_dashboard="$(docker inspect --format '{{.State.Status}}:{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$dashboard_cid" 2>/dev/null || echo 'inspect_failed')"
      else
        last_dashboard="missing"
      fi

      if [[ "$last_platform" == "running:healthy" && "$last_dashboard" == "running:healthy" ]]; then
        printf 'Both platform and dashboard are running and healthy.\n'
        break
      fi

      if [[ "$last_platform" == exited:* || "$last_platform" == dead:* || "$last_dashboard" == exited:* || "$last_dashboard" == dead:* ]]; then
        die "service terminated during startup (platform=$last_platform, dashboard=$last_dashboard)"
      fi

      sleep 2
    done

    if [[ "$last_platform" != "running:healthy" || "$last_dashboard" != "running:healthy" ]]; then
      die "timed out waiting 90s for healthy services (platform=$last_platform, dashboard=$last_dashboard)"
    fi
  fi
fi

if [[ "$MODE" == "verify" ]]; then
  [[ -f "$ENV_FILE" && -r "$ENV_FILE" ]] || die "cannot read --env-file: $ENV_FILE"
  python3 - "$ENV_FILE" "$SECRET_OUT" <<'PY'
import os
import re
import sys

env_file, secret_out = sys.argv[1:3]

def fail(msg):
    sys.stderr.write(f"ERROR: {msg}\n")
    sys.exit(1)

def parse_env_value(raw_val):
    v = raw_val.strip()
    if len(v) >= 2 and v[0] == "'" and v[-1] == "'":
        return v[1:-1]
    if len(v) >= 2 and v[0] == '"' and v[-1] == '"':
        inner = v[1:-1]
        out = []
        i = 0
        while i < len(inner):
            if inner[i] == "\\" and i + 1 < len(inner):
                nxt = inner[i + 1]
                if nxt in ('\\', '"', '$'):
                    out.append(nxt)
                    i += 2
                    continue
            out.append(inner[i])
            i += 1
        return "".join(out)
    # Strip trailing unquoted comment preceded by whitespace.
    v = re.sub(r"\s+#.*$", "", v).strip()
    return v

found = {}
pat = re.compile(r"^[ \t]*(?:export[ \t]+)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*=(.*)$")
with open(env_file, "r", encoding="utf-8") as fh:
    for line in fh:
        stripped = line.lstrip()
        if not stripped or stripped.startswith("#"):
            continue
        m = pat.match(line.rstrip("\r\n"))
        if not m:
            continue
        found[m.group(1)] = parse_env_value(m.group(2))

secret = found.get("VERIFORGE_GITHUB_APP_WEBHOOK_SECRET", "")
if not secret.strip():
    fallback = found.get("VERIFORGE_GITHUB_WEBHOOK_SECRET", "")
    if fallback.strip():
        secret = fallback
        print("Loaded webhook secret from VERIFORGE_GITHUB_WEBHOOK_SECRET fallback.")
    else:
        fail(f"VERIFORGE_GITHUB_APP_WEBHOOK_SECRET is not set in {env_file}")

if "\n" in secret or "\r" in secret:
    fail("webhook secret in --env-file contains CR/LF")

fd = os.open(secret_out, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
try:
    os.write(fd, secret.encode("utf-8"))
finally:
    os.close(fd)
os.chmod(secret_out, 0o600)
PY
fi

if [[ "$SKIP_PING" -eq 0 ]]; then
  python3 - "$WEBHOOK_URL" "$SECRET_OUT" <<'PY'
import hashlib
import hmac
import ipaddress
import json
import sys
import urllib.error
import urllib.parse
import urllib.request
import uuid

webhook_url_raw, secret_path = sys.argv[1:3]

def fail(msg):
    sys.stderr.write(f"ERROR: {msg}\n")
    sys.exit(1)

u = urllib.parse.urlparse(webhook_url_raw.strip())
if u.username or u.password or not u.hostname:
    fail("invalid --webhook-url")
scheme = u.scheme.lower()
if scheme == "https":
    pass
elif scheme == "http":
    host = u.hostname.lower()
    is_loopback = host == "localhost"
    if not is_loopback:
        try:
            is_loopback = ipaddress.ip_address(host).is_loopback
        except ValueError:
            is_loopback = False
    if not is_loopback:
        fail("invalid --webhook-url: http is only allowed for loopback hosts")
else:
    fail("invalid --webhook-url: scheme must be https (or loopback http)")

with open(secret_path, "rb") as fh:
    secret_bytes = fh.read()
if not secret_bytes or not secret_bytes.strip():
    fail("webhook secret is empty")

payload = b'{"zen":"Veriforge ping check","hook_id":1}'
valid_hex = hmac.new(secret_bytes, payload, hashlib.sha256).hexdigest()
valid_sig = f"sha256={valid_hex}"
bad_hex = "0" * 64
if bad_hex == valid_hex:
    bad_hex = "f" * 64
bad_sig = f"sha256={bad_hex}"

def post_ping(sig_header):
    req = urllib.request.Request(
        webhook_url_raw.strip(),
        data=payload,
        method="POST",
        headers={
            "Content-Type": "application/json",
            "X-GitHub-Event": "ping",
            "X-GitHub-Delivery": str(uuid.uuid4()),
            "X-Hub-Signature-256": sig_header,
            "User-Agent": "GitHub-Hookshot/veriforge-verify",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            return getattr(resp, "status", resp.getcode()), resp.read(65536)
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read(65536)
    except urllib.error.URLError as exc:
        fail(f"webhook ping request failed: {exc.reason}")

status_ok, body_ok = post_ping(valid_sig)
if status_ok != 200:
    fail(f"signed ping check failed: expected HTTP 200, got HTTP {status_ok}")

try:
    parsed = json.loads(body_ok.decode("utf-8"))
except Exception:
    fail("signed ping check failed: HTTP 200 response was not valid JSON")

if not isinstance(parsed, dict) or parsed.get("status") != "pong":
    fail("signed ping check failed: JSON response did not contain status=pong")

status_bad, _ = post_ping(bad_sig)
if status_bad != 401:
    fail(f"invalid-signature fail-closed check failed: expected HTTP 401, got HTTP {status_bad}")

print("Webhook ping verification passed: valid HMAC -> HTTP 200 (status=pong), invalid HMAC -> HTTP 401.")
PY
fi

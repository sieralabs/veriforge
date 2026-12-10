# Veriforge security gateway

The gateway listens on `127.0.0.1:8091` by default. `/healthz` is intentionally unauthenticated for liveness checks. `POST /v1/validate` requires an `Authorization: Bearer <token>` header and accepts only the exact command strings defined in `src/main.rs`. `POST /v1/scan` requires the same bearer credential, shares the validation rate budget, and accepts `{"source": "<code text>"}`; it returns deterministic path-traversal findings (`severity`, `line`, `message`) when it recognizes a user-controlled path source (CLI argument, environment variable, request parameter, or a path-named function parameter) reaching a file open/write/create operation without an intervening validation step (canonicalization, allowlist, prefix check, or traversal rejection). The scan is a heuristic, line-oriented pattern check rather than a dataflow analysis: it recognizes a fixed set of source, sink, and validation patterns, can both miss and over-report flows that use constructs it does not model, and an empty result is not proof that a path is safe. Hardcoded literal paths and validated paths are generally not reported.

Protected administration endpoints require the separate `VERIFORGE_SECURITY_ADMIN_TOKEN` credential and never return or log token material: `POST /v1/admin/token/rotate` replaces the validation token with an OS-random 256-bit token, `POST /v1/admin/token/revoke` disables it, and `POST /v1/admin/token/reload` reloads and validates `VERIFORGE_SECURITY_TOKEN`. If the admin credential is not configured, validation remains backward-compatible but administration is unavailable. Rotation intentionally returns only `{"status":"rotated"}` and does not deliver the replacement; clients must be reprovisioned through the configured out-of-band secret-management workflow. A revoked token cannot be restored by reload in the same process; restart the gateway with the intended credential or perform a new rotation. Every response includes an `X-Request-Id` (or preserves a valid supplied one), and validation, administration, failed authentication, and health use separate 30-per-second budgets. Administrative audit events retain only the event name and a server-generated audit ID; the response correlation ID is never stored in the audit record.

The process fails closed at startup unless `VERIFORGE_SECURITY_TOKEN` is set to a non-empty visible-ASCII value without whitespace, no longer than 512 bytes. When set, `VERIFORGE_SECURITY_ADMIN_TOKEN` must satisfy the same constraints. Tokens are compared in constant time and are never logged or returned in errors. Revocation is process-local; durable revocation across restart requires a deployment-level persistent credential/revocation store, which is an accepted risk until that contract is provisioned. Remote deployments must put the service behind TLS and restrict direct access to the listener; do not send bearer credentials over an unprotected network path.

Requests are limited to 16 KiB and five seconds. Validation JSON rejects unknown fields, malformed JSON, control characters, empty or oversized commands, and commands outside the explicit allowlist. The gateway validates command intent only; it does not execute commands or invoke a shell.

The local quickstart below stores a reusable bearer token and sends it to whichever process is listening on `127.0.0.1:8091`; the client does not authenticate the loopback listener. Use it only on a trusted machine where untrusted local processes cannot bind or intercept that port, and stop the gateway before deleting or rotating the token because removing the file does not revoke a token already loaded by a running process.

Start the server in one terminal:

```sh
(
if [ ! -f Cargo.toml ] || [ ! -f src/main.rs ]; then
  cd services/security-rust || {
    printf '%s\n' 'run this example from the repository root or services/security-rust' >&2
    exit 1
  }
fi
case "${XDG_STATE_HOME:-}" in /*) state_root="$XDG_STATE_HOME";; *) state_root="$HOME/.local/state";; esac
token_dir="$state_root/veriforge"
token_file="$token_dir/security-token"
original_umask=$(umask)
umask 077
mkdir -p "$state_root"
lock_path="$state_root/veriforge.start.lock"
if ! command -v flock >/dev/null 2>&1; then
  printf '%s\n' 'flock is required for serialized gateway startup and token rotation' >&2
  exit 1
fi
if [ -L "$lock_path" ]; then
  printf '%s\n' 'refusing a symlinked startup lock' >&2
  exit 1
fi
if [ ! -e "$lock_path" ]; then
  (umask 077; set -o noclobber; : >"$lock_path") 2>/dev/null || true
fi
if [ -L "$lock_path" ] || ! exec 9<>"$lock_path"; then
  printf '%s\n' 'cannot open the startup lock safely' >&2
  exit 1
fi
if ! python3 - <<'PY'
import os
import stat

lock_stat = os.fstat(9)
if (not stat.S_ISREG(lock_stat.st_mode) or lock_stat.st_uid != os.getuid() or
        stat.S_IMODE(lock_stat.st_mode) != 0o600):
    raise SystemExit('refusing an unsafe startup lock')
PY
then
  exit 1
fi
if ! flock -n 9; then
  printf '%s\n' 'another gateway startup or token rotation is already in progress' >&2
  exit 1
fi
health_status=$(curl -q --noproxy 127.0.0.1 --connect-timeout 1 --max-time 2 -sS -o /dev/null -w '%{http_code}' http://127.0.0.1:8091/healthz || true)
if [ "$health_status" = 200 ] || [ "$health_status" = 429 ]; then
  printf '%s\n' 'gateway is already running; stop it before initializing or rotating its token' >&2
  exit 1
fi
if [ -L "$token_dir" ]; then
  printf '%s\n' 'refusing a symlinked token directory' >&2
  exit 1
fi
token_dir_created=0
if [ -L "$token_dir" ]; then
  printf '%s\n' 'refusing a symlinked token directory' >&2
  exit 1
elif [ -e "$token_dir" ]; then
  if [ ! -d "$token_dir" ] || [ ! -O "$token_dir" ]; then
    printf '%s\n' 'refusing an unowned or inaccessible token directory' >&2
    exit 1
  fi
else
  if ! mkdir "$token_dir"; then
    printf '%s\n' 'cannot create the token directory' >&2
    exit 1
  fi
  token_dir_created=1
fi
protect_token_dir() {
  TOKEN_DIR="$1" python3 - <<'PY'
import os
import stat

directory = os.environ["TOKEN_DIR"]
dir_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
try:
    directory_stat = os.fstat(dir_fd)
    if directory_stat.st_uid != os.getuid():
        raise SystemExit("refusing an unowned token directory")
    os.fchmod(dir_fd, 0o700)
finally:
    os.close(dir_fd)
PY
}
if [ "$token_dir_created" -eq 1 ]; then
  if ! protect_token_dir "$token_dir"; then
    printf '%s\n' 'cannot protect the token directory' >&2
    exit 1
  fi
else
  if ! TOKEN_DIR="$token_dir" python3 - <<'PY'
import os
import stat

directory = os.environ["TOKEN_DIR"]
directory_stat = os.stat(directory, follow_symlinks=False)
if (not stat.S_ISDIR(directory_stat.st_mode) or directory_stat.st_uid != os.getuid() or
        stat.S_IMODE(directory_stat.st_mode) != 0o700):
    raise SystemExit("refusing an unsafe existing token directory")
PY
  then
    exit 1
  fi
fi
load_token() {
  TOKEN_DIR="$1" TOKEN_NAME="$2" python3 - <<'PY'
import os
import stat
import sys

directory = os.environ["TOKEN_DIR"]
name = os.environ["TOKEN_NAME"]
dir_fd = file_fd = None
try:
    dir_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    directory_stat = os.fstat(dir_fd)
    if directory_stat.st_uid != os.getuid() or stat.S_IMODE(directory_stat.st_mode) != 0o700:
        raise SystemExit("refusing an unsafe token directory")
    file_fd = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=dir_fd)
    file_stat = os.fstat(file_fd)
    if (not stat.S_ISREG(file_stat.st_mode) or file_stat.st_uid != os.getuid() or
            stat.S_IMODE(file_stat.st_mode) != 0o600):
        raise SystemExit("refusing an unsafe token file")
    token = os.read(file_fd, 514)
    if token.endswith(b"\n"):
        token = token[:-1]
finally:
    if file_fd is not None:
        os.close(file_fd)
    if dir_fd is not None:
        os.close(dir_fd)
if not 1 <= len(token) <= 512 or any(not 33 <= byte <= 126 for byte in token):
    raise SystemExit("token file contains invalid token characters")
sys.stdout.buffer.write(token)
PY
}

create_token() {
  TOKEN_DIR="$1" TOKEN_VALUE="$2" python3 - <<'PY'
import os
import secrets
import stat

directory = os.environ["TOKEN_DIR"]
token = os.environ["TOKEN_VALUE"].encode("ascii")
if not 1 <= len(token) <= 512 or any(not 33 <= byte <= 126 for byte in token):
    raise SystemExit("generated token is invalid")
dir_fd = file_fd = None
temporary_name = None
try:
    dir_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    directory_stat = os.fstat(dir_fd)
    if directory_stat.st_uid != os.getuid() or stat.S_IMODE(directory_stat.st_mode) != 0o700:
        raise SystemExit("refusing an unsafe token directory")
    for _ in range(10):
        candidate = ".security-token." + secrets.token_hex(8)
        try:
            file_fd = os.open(candidate, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=dir_fd)
            temporary_name = candidate
            break
        except FileExistsError:
            continue
    if file_fd is None:
        raise SystemExit("cannot create a unique temporary token file")
    remaining = memoryview(token)
    while remaining:
        remaining = remaining[os.write(file_fd, remaining):]
    os.fsync(file_fd)
    os.close(file_fd)
    file_fd = None
    os.link(temporary_name, "security-token", src_dir_fd=dir_fd, dst_dir_fd=dir_fd, follow_symlinks=False)
    os.fsync(dir_fd)
    os.unlink(temporary_name, dir_fd=dir_fd)
    temporary_name = None
    os.fsync(dir_fd)
except Exception as exc:
    if temporary_name is not None:
        try:
            os.unlink(temporary_name, dir_fd=dir_fd)
        except OSError:
            pass
    raise SystemExit(f"cannot create token safely: {exc}")
finally:
    if file_fd is not None:
        os.close(file_fd)
    if dir_fd is not None:
        os.close(dir_fd)
PY
}

# Stop the gateway before deleting or rotating the token: removing the file
# cannot revoke a token already loaded by a running or starting process.
if [ -e "$token_file" ] || [ -L "$token_file" ]; then
  if ! token="$(load_token "$token_dir" security-token)"; then
    printf '%s\n' 'refusing an unsafe or invalid existing token; remove it only for intentional rotation' >&2
    exit 1
  fi
else
  token="$(openssl rand -hex 32)" || {
    printf '%s\n' 'cannot generate a token' >&2
    exit 1
  }
  if ! create_token "$token_dir" "$token"; then
    printf '%s\n' 'cannot create or protect the token' >&2
    exit 1
  fi
fi
export VERIFORGE_SECURITY_TOKEN="$token" # use secret-store injection in production
umask "$original_umask"
cargo run
)
```

Then, from a second terminal, load the same local token file and send a request:

```sh
(
# Use the same HOME and XDG_STATE_HOME values as the server terminal.
# If XDG_STATE_HOME was unset there, leave it unset here too.
case "${XDG_STATE_HOME:-}" in /*) state_root="$XDG_STATE_HOME";; *) state_root="$HOME/.local/state";; esac
token_dir="$state_root/veriforge"
token_file="$token_dir/security-token"
load_token() {
  TOKEN_DIR="$1" TOKEN_NAME="$2" python3 - <<'PY'
import os
import stat
import sys

directory = os.environ["TOKEN_DIR"]
name = os.environ["TOKEN_NAME"]
dir_fd = file_fd = None
try:
    dir_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    directory_stat = os.fstat(dir_fd)
    if directory_stat.st_uid != os.getuid() or stat.S_IMODE(directory_stat.st_mode) != 0o700:
        raise SystemExit("refusing an unsafe token directory")
    file_fd = os.open(name, os.O_RDONLY | os.O_NONBLOCK | os.O_NOFOLLOW, dir_fd=dir_fd)
    file_stat = os.fstat(file_fd)
    if (not stat.S_ISREG(file_stat.st_mode) or file_stat.st_uid != os.getuid() or
            stat.S_IMODE(file_stat.st_mode) != 0o600):
        raise SystemExit("refusing an unsafe token file")
    token = os.read(file_fd, 514)
    if token.endswith(b"\n"):
        token = token[:-1]
finally:
    if file_fd is not None:
        os.close(file_fd)
    if dir_fd is not None:
        os.close(dir_fd)
if not 1 <= len(token) <= 512 or any(not 33 <= byte <= 126 for byte in token):
    raise SystemExit("token file contains invalid token characters")
sys.stdout.buffer.write(token)
PY
}
if ! token="$(load_token "$token_dir" security-token)"; then
  printf '%s\n' 'refusing an unsafe or missing token file' >&2
  exit 1
fi
export VERIFORGE_SECURITY_TOKEN="$token"
python3 - <<'PY' | curl -q --config -
import os

token = os.environ["VERIFORGE_SECURITY_TOKEN"]
if not (1 <= len(token) <= 512) or any(not 33 <= ord(char) <= 126 for char in token):
    raise SystemExit("token file contains invalid token characters")
token = token.replace("\\", "\\\\").replace('"', '\\"')
print('url = "http://127.0.0.1:8091/v1/validate"')
print('noproxy = "127.0.0.1"')
print(f'header = "Authorization: Bearer {token}"')
print('header = "Content-Type: application/json"')
print('data = "{\\"command\\":\\"git diff --check\\"}"')
PY
)
```

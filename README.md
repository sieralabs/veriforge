# Veriforge

Autonomous engineering intelligence: **verify, fix, ship**.

Veriforge is a multi-service foundation for evidence-based code review, secure validation, and automated remediation.

## Initial architecture

- `services/platform-go` — Go API/orchestrator; owns review jobs and service boundaries. Its `internal/review` package ports the proven diff/config behavior from CodeMonster and adds validated finding deduplication.
- `services/ai-python` — Python AI service; owns analysis and finding synthesis.
- `services/security-rust` — Rust security gateway; owns validation policy and sandbox boundary.
- `apps/dashboard` — TypeScript dashboard shell.
- `contracts` — versioned JSON contracts shared by every service.

## Local development

The Rust quickstart stores a reusable bearer token under the user-owned state directory and sends it to `127.0.0.1:8091`. Use this workflow only on a machine where untrusted local processes cannot bind or intercept that port; the client does not authenticate the loopback listener before sending the token. Stop the gateway before deleting or rotating the token, because removing the file does not revoke a token already loaded by a running process.

```bash
# Go API
cd services/platform-go && go run .

# Python AI service
cd services/ai-python && python3 server.py

# Rust security gateway
(
cd services/security-rust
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
export VERIFORGE_SECURITY_TOKEN="$token" # use a secret-store injection in production
umask "$original_umask"
cargo run
)

# In a second terminal, load the same local token file and validate a command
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

# Dashboard
cd apps/dashboard && npm install && npm run dev
```

The default ports are `8080` (Go), `8090` (Python), `8091` (Rust), and `5173` (dashboard).

## Design rules

1. Services communicate through versioned contracts, not shared implementation details.
2. Only the Go platform creates review jobs and publishes final findings.
3. Python may propose findings; the Rust gateway must validate repository commands.
4. Repository code is untrusted input and must never receive platform secrets.
5. Every service exposes `/healthz` and returns structured JSON errors.

### Review job lifecycle API

`POST /v1/reviews` accepts a review job and returns `202 Accepted` with the
queued `review-result` representation. A request with an `Idempotency-Key` can
be replayed safely: the same key and payload return the existing result, while
a different payload returns `409 Conflict`. A request without a key is still
stored, so if its `202` response is lost, callers can reconcile it with
`GET /v1/reviews/{job_id}`. The lookup returns the current `review-result` or a
structured `404` when the job is unknown; it does not mutate or enqueue work.

The initial lifecycle store is process-local and has no identity, tenant, or
ownership contract. Consequently, authorization for these endpoints must be
provided by the deployment boundary, and operators must treat job identifiers
as non-secret handles. Persistence, retention/quota, and cross-instance state
handoff remain explicit follow-up work rather than hidden behavior.

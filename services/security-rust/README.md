# Veriforge security gateway

The gateway listens on `127.0.0.1:8091` by default. `/healthz` is intentionally unauthenticated for liveness checks. `POST /v1/validate` requires an `Authorization: Bearer <token>` header and accepts only the exact command strings defined in `src/main.rs`.

The process fails closed at startup unless `VERIFORGE_SECURITY_TOKEN` is set to a non-empty visible-ASCII value without whitespace, no longer than 512 bytes. The token is compared in constant time and is never logged or returned in errors. Remote deployments must put the service behind TLS and restrict direct access to the listener; do not send bearer credentials over an unprotected network path.

Requests are limited to 16 KiB and five seconds. Validation JSON rejects unknown fields, malformed JSON, control characters, empty or oversized commands, and commands outside the explicit allowlist. The gateway validates command intent only; it does not execute commands or invoke a shell.

Start the server in one terminal:

```sh
(
if [ ! -f Cargo.toml ] || [ ! -f src/main.rs ]; then
  cd services/security-rust || {
    printf '%s\n' 'run this example from the repository root or services/security-rust' >&2
    exit 1
  }
fi
case "${XDG_CACHE_HOME:-}" in /*) cache_root="$XDG_CACHE_HOME";; *) cache_root="$HOME/.cache";; esac
token_dir="$cache_root/veriforge"
token_file="$token_dir/security-token"
if curl -fsS http://127.0.0.1:8091/healthz >/dev/null 2>&1; then
  printf '%s\n' 'gateway is already running; stop it before initializing or rotating its token' >&2
  exit 1
fi
umask 077
if [ -L "$token_dir" ]; then
  printf '%s\n' 'refusing a symlinked token directory' >&2
  exit 1
fi
mkdir -p "$token_dir"
if [ ! -d "$token_dir" ] || [ ! -O "$token_dir" ]; then
  printf '%s\n' 'refusing an unowned or inaccessible token directory' >&2
  exit 1
fi
if ! chmod 700 "$token_dir"; then
  printf '%s\n' 'cannot protect the token directory' >&2
  exit 1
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
    file_fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=dir_fd)
    file_stat = os.fstat(file_fd)
    if (not stat.S_ISREG(file_stat.st_mode) or file_stat.st_uid != os.getuid() or
            stat.S_IMODE(file_stat.st_mode) != 0o600):
        raise SystemExit("refusing an unsafe token file")
    token = os.read(file_fd, 513)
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

if [ -e "$token_file" ] || [ -L "$token_file" ]; then
  token="$(load_token "$token_dir" security-token)" || {
    printf '%s\n' 'refusing an unsafe or invalid existing token; remove it only for intentional rotation' >&2
    exit 1
  }
else
  tmp_file="$(mktemp "$token_dir/.security-token.XXXXXX")" || {
    printf '%s\n' 'cannot create a temporary token file safely' >&2
    exit 1
  }
  trap 'rm -f "$tmp_file"' EXIT
  token="$(openssl rand -hex 32)" || {
    printf '%s\n' 'cannot generate a token' >&2
    exit 1
  }
  if ! chmod 600 "$tmp_file" || ! printf '%s' "$token" > "$tmp_file"; then
    printf '%s\n' 'cannot generate or protect the token' >&2
    exit 1
  fi
  if [ ! -f "$tmp_file" ] || [ ! -O "$tmp_file" ]; then
    printf '%s\n' 'refusing an unsafe temporary token file' >&2
    exit 1
  fi
  if ! ln "$tmp_file" "$token_file"; then
    printf '%s\n' 'token file was created concurrently; refusing to replace it' >&2
    exit 1
  fi
  rm -f "$tmp_file"
  trap - EXIT
fi
export VERIFORGE_SECURITY_TOKEN="$token" # use secret-store injection in production
cargo run
)
```

Then, from a second terminal, load the same local token file and send a request:

```sh
case "${XDG_CACHE_HOME:-}" in /*) cache_root="$XDG_CACHE_HOME";; *) cache_root="$HOME/.cache";; esac
token_dir="$cache_root/veriforge"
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
    file_fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW, dir_fd=dir_fd)
    file_stat = os.fstat(file_fd)
    if (not stat.S_ISREG(file_stat.st_mode) or file_stat.st_uid != os.getuid() or
            stat.S_IMODE(file_stat.st_mode) != 0o600):
        raise SystemExit("refusing an unsafe token file")
    token = os.read(file_fd, 513)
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
export VERIFORGE_SECURITY_TOKEN="$(load_token "$token_dir" security-token)" || {
  printf '%s\n' 'refusing an unsafe or missing token file' >&2
  exit 1
}
python3 - <<'PY' | curl --config -
import os

token = os.environ["VERIFORGE_SECURITY_TOKEN"]
if not (1 <= len(token) <= 512) or any(not 33 <= ord(char) <= 126 for char in token):
    raise SystemExit("token file contains invalid token characters")
token = token.replace("\\", "\\\\").replace('"', '\\"')
print('url = "http://127.0.0.1:8091/v1/validate"')
print(f'header = "Authorization: Bearer {token}"')
print('header = "Content-Type: application/json"')
print('data = "{\\"command\\":\\"git diff --check\\"}"')
PY
```

# Veriforge security gateway

The gateway listens on `127.0.0.1:8091` by default. `/healthz` is intentionally unauthenticated for liveness checks. `POST /v1/validate` requires an `Authorization: Bearer <token>` header and accepts only the exact command strings defined in `src/main.rs`.

The process fails closed at startup unless `VERIFORGE_SECURITY_TOKEN` is set to a non-empty visible-ASCII value without whitespace, no longer than 512 bytes. The token is compared in constant time and is never logged or returned in errors. Remote deployments must put the service behind TLS and restrict direct access to the listener; do not send bearer credentials over an unprotected network path.

Requests are limited to 16 KiB and five seconds. Validation JSON rejects unknown fields, malformed JSON, control characters, empty or oversized commands, and commands outside the explicit allowlist. The gateway validates command intent only; it does not execute commands or invoke a shell.

Start the server in one terminal:

```sh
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
if ! chmod 700 "$token_dir" || [ ! -O "$token_dir" ]; then
  printf '%s\n' 'refusing an unowned or inaccessible token directory' >&2
  exit 1
fi
if [ -e "$token_file" ] || [ -L "$token_file" ]; then
  printf '%s\n' 'token file already exists; stop the gateway, remove it, and restart to rotate safely' >&2
  exit 1
fi
if ! (set -C; : > "$token_file") 2>/dev/null; then
  printf '%s\n' 'cannot create the token file safely' >&2
  exit 1
fi
if [ -L "$token_file" ] || [ ! -f "$token_file" ] || [ ! -O "$token_file" ]; then
  printf '%s\n' 'refusing an unsafe token file' >&2
  exit 1
fi
if ! chmod 600 "$token_file"; then
  printf '%s\n' 'cannot protect the token file' >&2
  exit 1
fi
if [ ! -s "$token_file" ]; then
  if ! openssl rand -hex 32 > "$token_file"; then
    printf '%s\n' 'cannot generate the token' >&2
    exit 1
  fi
fi # use secret-store injection in production
export VERIFORGE_SECURITY_TOKEN="$(cat "$token_file")"
cargo run
```

Then, from a second terminal, load the same local token file and send a request:

```sh
case "${XDG_CACHE_HOME:-}" in /*) cache_root="$XDG_CACHE_HOME";; *) cache_root="$HOME/.cache";; esac
token_file="$cache_root/veriforge/security-token"
if [ -L "$token_file" ] || [ ! -f "$token_file" ] || [ ! -O "$token_file" ]; then
  printf '%s\n' 'refusing an unsafe or missing token file' >&2
  exit 1
fi
export VERIFORGE_SECURITY_TOKEN="$(cat "$token_file")"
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

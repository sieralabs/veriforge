# Veriforge

Autonomous engineering intelligence: **verify, fix, ship**.

Veriforge is a multi-service foundation for evidence-based code review, secure validation, and automated remediation.

## Initial architecture

- `services/platform-go` — Go API/orchestrator; owns review jobs and service boundaries.
- `services/ai-python` — Python AI service; owns analysis and finding synthesis.
- `services/security-rust` — Rust security gateway; owns validation policy and sandbox boundary.
- `apps/dashboard` — TypeScript dashboard shell.
- `contracts` — versioned JSON contracts shared by every service.

## Local development

```bash
# Go API
cd services/platform-go && go run .

# Python AI service
cd services/ai-python && python3 server.py

# Rust security gateway
(
cd services/security-rust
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
if [ -e "$token_file" ] || [ -L "$token_file" ]; then
  printf '%s\n' 'token file already exists; stop the gateway, remove it, and restart to rotate safely' >&2
  exit 1
fi
tmp_file="$(mktemp "$token_dir/.security-token.XXXXXX")" || {
  printf '%s\n' 'cannot create a temporary token file safely' >&2
  exit 1
}
trap 'rm -f "$tmp_file"' EXIT
if ! chmod 600 "$tmp_file" || ! openssl rand -hex 32 > "$tmp_file"; then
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
trap - EXIT # use a secret-store injection in production
export VERIFORGE_SECURITY_TOKEN="$(cat "$token_file")"
cargo run
)

# In a second terminal, load the same local token file and validate a command
case "${XDG_CACHE_HOME:-}" in /*) cache_root="$XDG_CACHE_HOME";; *) cache_root="$HOME/.cache";; esac
token_dir="$cache_root/veriforge"
token_file="$token_dir/security-token"
if [ -L "$token_dir" ] || [ ! -d "$token_dir" ] || [ ! -O "$token_dir" ] ||
   [ -L "$token_file" ] || [ ! -f "$token_file" ] || [ ! -O "$token_file" ]; then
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

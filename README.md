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
cd services/security-rust
case "${XDG_CACHE_HOME:-}" in /*) cache_root="$XDG_CACHE_HOME";; *) cache_root="$HOME/.cache";; esac
token_dir="$cache_root/veriforge"
token_file="$token_dir/security-token"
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
if [ ! -e "$token_file" ]; then (set -C; : > "$token_file") 2>/dev/null || true; fi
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
fi # use a secret-store injection in production
export VERIFORGE_SECURITY_TOKEN="$(cat "$token_file")"
cargo run

# In a second terminal, load the same local token file and validate a command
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

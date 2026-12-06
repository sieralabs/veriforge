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
token_file="${XDG_CACHE_HOME:-$HOME/.cache}/veriforge-security-token"
umask 077
mkdir -p "$(dirname "$token_file")"
touch "$token_file"
chmod 600 "$token_file"
openssl rand -hex 32 > "$token_file" # use a secret-store injection in production
export VERIFORGE_SECURITY_TOKEN="$(cat "$token_file")"
cargo run

# In a second terminal, load the same local token file and validate a command
token_file="${XDG_CACHE_HOME:-$HOME/.cache}/veriforge-security-token"
export VERIFORGE_SECURITY_TOKEN="$(cat "$token_file")"
python3 - <<'PY' | curl --config -
import os

token = os.environ["VERIFORGE_SECURITY_TOKEN"]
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

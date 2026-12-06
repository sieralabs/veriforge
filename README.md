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

```bash
# Go API
cd services/platform-go && go run .

# Python AI service
cd services/ai-python && python3 server.py

# Rust security gateway (use a disposable local token; see its README for the request example)
cd services/security-rust
export VERIFORGE_SECURITY_TOKEN="$(openssl rand -hex 32)"
cargo run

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

## Porting strategy

The Go review core is being ported in small, benchmarkable slices from the working CodeMonster behavior. The first slice covers safe Git diff extraction, changed-line parsing, environment/payload configuration resolution, finding validation, and deterministic deduplication. Agent/model orchestration will be added only after these contracts are stable and covered by parity tests.

# Veriforge architecture

```text
GitHub webhook / GitHub App / open review / SDK / MCP / CLI
     |
     v
Go platform/orchestrator :8080
     | review job contract
     +--> Python AI service :8090
     |      findings proposal (deterministic fallback without a model key)
     +--> Rust security gateway :8091
     |      command allowlist + 21-rule pattern scan (not a SAST tool)
     +--> Python sandbox broker (Unix socket)
     |      per-run E2B cloud sandboxes for workspace code runs
     v
final review result -> GitHub / dashboard
```

## Ownership

| Area | Owner | Responsibility |
|---|---|---|
| `services/platform-go` | Go | API, job lifecycle, orchestration, Bug Bank retrieval, accounts, billing webhooks |
| `services/ai-python` | Python | analysis adapter and synthesis |
| `services/security-rust` | Rust | command validation and security boundary |
| `services/sandbox-runner` | Python | E2B sandbox broker; holds `E2B_API_KEY`, executes nothing on the host |
| `apps/dashboard` | TypeScript | operator UI, public review/workspace pages, account pages |
| `sdk/`, `mcp/`, `cli/` | TypeScript | open-review client, MCP server, terminal CLI |
| `contracts` | shared | backward-compatible request/response schemas |

These are all implemented, not stubs: model-provider reviews (with an honest
`model_status: "skipped"` deterministic fallback when no model key is
configured), durable lifecycle persistence, GitHub webhooks and the
installable GitHub App, and E2B sandbox execution all run in the Compose
stack today. Known bounds — language coverage, truncation, anonymous
budget, redaction limits, and the demo operator queue — are listed plainly
in the README [Limitations](../README.md#limitations) section.

## Deployment-owned bind and authentication boundary

The service processes HTTP requests on its configured bind address and port, but deployment owns the exposure boundary. `VERIFORGE_AI_HOST` and `VERIFORGE_AI_PORT` select the listener; deployments must bind the AI service to a private interface or loopback and must not expose port 8090 directly to untrusted networks. Authentication, TLS termination, ingress allowlists, and network policy belong to the deployment gateway in front of the service, not to this handler. The gateway must authenticate callers and restrict access before forwarding review jobs to `/v1/analyze`. The Compose stack keeps the platform, AI, and security services on internal networks and publishes only the dashboard on loopback; `scripts/self-host.sh` starts that stack with generated local secrets for a one-command trial.

## Go lifecycle store

Two backends share the same lifecycle semantics. Without a state path the
store is process-local: jobs are retained for 30 minutes after their last
lifecycle update, capped at 10,000 entries, and lost on restart. The Compose
stack sets `VERIFORGE_PLATFORM_STATE_PATH` inside the dataset volume, which
selects the durable file-backed store: terminal records are pruned after
`VERIFORGE_PLATFORM_RETENTION` (default `24h`; explicit `0` disables
age-based cleanup), retained records are capped by
`VERIFORGE_PLATFORM_MAX_JOBS` (default 1,000) and
`VERIFORGE_PLATFORM_MAX_CONTENT_BYTES` (default 128 MiB), and jobs survive
container recreates. In both backends, expired entries are removed during
store operations; when a cap is reached, only the oldest terminal jobs may
be evicted while active and retryable jobs are protected. Internal
generation tokens remain monotonic across expiry, eviction, and identifier
reuse. Cancellation returns the result captured atomically with the state
transition. Idempotency and tenant-ownership mappings are removed together
with their record on expiry or eviction and can then be reused.

# Veriforge architecture

```text
GitHub webhook
     |
     v
Go platform/orchestrator :8080
     | review job contract
     +--> Python AI service :8090
     |      findings proposal
     +--> Rust security gateway :8091
     |      validation policy
     v
final review result -> GitHub / dashboard
```

## Ownership

| Area | Owner | Responsibility |
|---|---|---|
| `services/platform-go` | Go | API, job lifecycle, orchestration |
| `services/ai-python` | Python | analysis adapter and synthesis |
| `services/security-rust` | Rust | command validation and security boundary |
| `apps/dashboard` | TypeScript | operator UI |
| `contracts` | shared | backward-compatible request/response schemas |

The first slice intentionally uses deterministic stubs. Model providers, queues, persistence, GitHub webhooks, and a real sandbox are follow-up milestones rather than hidden coupling in the foundation.

## Deployment-owned bind and authentication boundary

The service processes HTTP requests on its configured bind address and port, but deployment owns the exposure boundary. `VERIFORGE_AI_HOST` and `VERIFORGE_AI_PORT` select the listener; deployments must bind the AI service to a private interface or loopback and must not expose port 8090 directly to untrusted networks. Authentication, TLS termination, ingress allowlists, and network policy belong to the deployment gateway in front of the service, not to this deterministic first-slice handler. The gateway must authenticate callers and restrict access before forwarding review jobs to `/v1/analyze`.
## Go lifecycle store

The process-local lifecycle store retains jobs for 30 minutes after their last
lifecycle update and is capped at 10,000 entries. Expired entries are removed
during store operations; when the cap is reached, only the oldest terminal jobs
may be evicted while active and retryable jobs are protected. Internal
generation tokens remain monotonic across expiry, eviction, and identifier
reuse. Cancellation returns the result captured atomically with the state
transition. Idempotency and tenant-ownership mappings are removed together with
their record on expiry or eviction and can then be reused.

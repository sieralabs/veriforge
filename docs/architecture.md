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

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

The first slice intentionally uses deterministic stubs for model providers, queues, persistence, and GitHub webhooks. Real repository execution is isolated behind the Rust gateway's `sandbox::SandboxExecutor`: it requires bubblewrap and prlimit, verifies an exact commit, mounts source read-only, denies network egress, applies CPU/memory/wall-clock/output limits, captures only explicit artifacts, and cleans up its temporary root. It is a boundary primitive for an authorized orchestrator, not a replacement for job authorization or provenance.

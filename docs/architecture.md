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

## Authentication and authorization boundary

The Go platform requires `VERIFORGE_PLATFORM_AUTH_IDENTITIES` in production. It
is a JSON array of configured principals with an opaque bearer token, stable
principal ID, tenant ID, repository scope, and one role: `owner`, `operator`,
`reviewer`, or `service`. Tokens are compared in constant time and are never
returned, logged, or retained in audit records. Service-to-service callers use
the same bearer contract with the `service` role; this is application
authentication, not a replacement for private network or TLS controls.

Review requests must include `Authorization: Bearer <token>` and
`X-Veriforge-Tenant`. The platform derives the repository scope from the
validated review job and requires both tenant and repository to match the
authenticated principal. Submission is allowed for `owner`, `operator`, and
`service`; reads are allowed for every role; cancellation is limited to
`owner` and `operator`. Missing credentials, invalid credentials, tenant
mismatches, repository mismatches, and insufficient roles receive the same
structured `403 forbidden` response and create bounded denial audit records.

The initial audit sink is process-local and bounded to 1,024 records. Records
contain event, principal ID, tenant, repository, outcome, and server time only;
they do not contain bearer tokens, request bodies, or caller-controlled
correlation data. Durable audit storage and key rotation remain deployment or
later persistence work.

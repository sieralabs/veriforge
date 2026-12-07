# GitHub webhook integration (non-PR scope)

The platform exposes `POST /v1/webhooks/github` as a bounded, synchronous intake boundary. It is an adapter only: accepted events are mapped to the existing `ReviewJob` in memory and submitted through the tenant-aware `Orchestrator.SubmitOwned`; no shared JSON contract was changed.

## Verification and permissions

The handler reads at most 1 MiB, requires `X-Veriforge-Timestamp` within the configured replay window, and verifies `X-Hub-Signature-256` with constant-time HMAC-SHA256 over the raw body plus timestamp, delivery ID, and event name. Replay handling uses the authenticated delivery's idempotency key (`github:<delivery>`) and a bounded in-process delivery-retention set; metadata tampering therefore cannot turn a valid body signature into a different replay key. Repository authorization is an explicit allowlist configured by `VERIFORGE_GITHUB_ALLOWED_REPOSITORIES`; an empty allowlist denies all webhook events. `VERIFORGE_GITHUB_WEBHOOK_TENANT` is required and binds every webhook-created job to one tenant, so status, cancellation, and idempotency replay checks use the same ownership boundary. This keeps installation/repository permission policy outside the parser and prevents an unconfigured endpoint from accepting events.

## Supported mapping

Only `pull_request` actions `opened`, `reopened`, and `synchronize` are accepted. They map the repository, PR number, and `pull_request.head.sha` to a review job. `check_run` actions `requested` and `rerequested` are accepted and map `check_run.head_sha`; the first linked PR number is retained when GitHub provides one. Other events/actions return `400`.

The delivery ID is the idempotency key (`github:<delivery>`), and the generated job ID is scoped to event and delivery. A first accepted delivery returns `202`; the same delivery and equivalent payload returns `200`; a conflicting reuse returns `409`. Authentication failures return `401`, authorization failures return `403`, and bounded body failures return `413`. The adapter does not mark a delivery before queue submission, so a downstream queue failure can return `503` and GitHub can retry the same delivery ID.

## Integration interface

The current implementation uses `githubWebhookHandlerWith(*Orchestrator, GitHubWebhookConfig)`. A production installation must provide the secret and repository allowlist through environment or replace this boundary with an installation-token/permission resolver without changing `ReviewJob`. This slice intentionally does not open a public port, configure DNS/TLS, call GitHub APIs, or mutate VPS state.
